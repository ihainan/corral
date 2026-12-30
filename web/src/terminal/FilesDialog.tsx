import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type DragEvent as ReactDragEvent, type FormEvent, type KeyboardEvent as ReactKeyboardEvent } from 'react'
import { useEffectOnChange, useWhenGone } from '../shown'
import { ArrowUp, Check, ChevronDown, ChevronRight, ChevronsDownUp, Clock, Copy, Download, Eye, EyeOff, FileQuestion, Folder, FolderOpen, FolderPlus, House, Image as ImageIcon, LocateFixed, MoreHorizontal, Pencil, PencilLine, Pin, PinOff, RotateCw, Search, SquareTerminal, Trash2, Upload, X } from 'lucide-react'
import { FileTypeIcon } from './fileIcons'
import { api, ApiError, errorText, postFile, type FileEntry, type FileListing } from '../api'
import { registerReloadBlocker } from '../leaveGuard'
import { getLang, hasKey, t } from '../i18n'
import { Confirm, Dialog, Field, LoadError, Menu, MenuLayer, copyText, isCoarseSheet, useToast, type MenuItem } from '../components/ui'
import { local } from '../storage'
import { PictureDialog } from './picture'
import { useDownload } from './pictureMeta'
import { IMAGE_EXT, suggestUntitledFolderName } from './filePreviewMeta'
import { hasCorralFileDrag, writeCorralFileDrag } from './fileDragPayload'
import { previewable, TextPreview } from './textPreview'
import { formatSize } from './fileSize'

export { formatSize }

export type InsertTarget = 'terminal' | 'composer'
export type GitFileStatus = 'M' | 'A' | 'D' | 'R' | '?' | 'U'

export interface InlineMkdirDraft {
  parentDir: string
  name: string
  busy: boolean
  error: string
  opSeq: number
}

export interface DockPinControl {
  pinned: boolean
  disabled: boolean
  title: string
  onToggle: () => void
}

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

type Props = {
  sessionId: string
  hostId?: number
  start: string | null // where the panel was last time on this page
  reveal?: string // a file to show: its folder opened, it marked (over start)
  insertTarget?: InsertTarget // where onInsert places the path (terminal vs message composer)
  gitStatusByPath?: ReadonlyMap<string, GitFileStatus>
  onPath: (p: string) => void
  onInsert: (path: string) => void // puts a path into the terminal (or the composer)
  onQuoteSelection?: (formattedQuote: string) => void
  onClose: () => void
}

type Kid = { entries?: FileEntry[]; truncated?: boolean; error?: string; loading: boolean }
type Upload = { key: number; name: string; progress: number; error?: string; abort: AbortController }
type RowMenuState = { dir: string; entry: FileEntry; anchor: DOMRect; at?: 'below' | 'point'; sheet: boolean; trigger: HTMLElement | null }
type BgMenuState = { anchor: DOMRect; trigger: HTMLElement | null }

export type FlatRow =
  | {
      kind: 'entry'
      key: string
      dir: string
      entry: FileEntry
      depth: number
      parentKey: string | null
      posInSet: number
      setSize: number
    }
  | {
      kind: 'mkdir'
      key: string
      dir: string
      depth: number
    }
  | {
      kind: 'note'
      key: string
      depth: number
      dir: string
      noteKind: 'error' | 'loading' | 'hidden' | 'empty' | 'cut'
      text?: string
      count?: number
    }

const HIDDEN_KEY = 'corral.files.hidden'
const FILTER_DEBOUNCE_MS = 150
const VIRTUAL_OVERSCAN = 8

export function computeFilesEntryRowHeight(coarse: boolean, fineDesktop: boolean, containerWidth: number): number {
  if (coarse) return 56
  if (fineDesktop) return 28
  return containerWidth > 0 && containerWidth <= 520 ? 52 : 44
}

export function computeFilesNoteRowHeight(coarse: boolean, fineDesktop: boolean): number {
  if (coarse) return 44
  return fineDesktop ? 28 : 36
}

export function computeFilesMkdirRowHeight(coarse: boolean, hasError: boolean): number {
  if (coarse) return hasError ? 68 : 48
  return hasError ? 52 : 32
}

export function formatMkdirError(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.code === 'bad_name' || e.code === 'bad_request') return t('files.badName')
    if (e.code === 'file_exists') return trOr('files.mkdirExists', '同名文件或文件夹已存在', 'A file or folder with this name already exists')
    if (e.code === 'permission_denied') return trOr('files.mkdirDenied', '没有权限在此目录创建文件夹', 'Permission denied to create folder here')
  }
  return errorText(e)
}

const join = (dir: string, name: string) => (dir === '/' ? '/' + name : dir + '/' + name)

export function isCurrentDirReady(path: string | null, loading: boolean, error = ''): boolean {
  return path !== null && !loading && !error
}

export function canUploadInFilesDialog(path: string | null, loading: boolean, error = ''): boolean {
  return path !== null && !loading && !error
}

export function replaceFilePath(dir: string, name: string): string {
  return join(dir, name)
}
// cleanPath spells a path the way the server answers with it (as Go's
// path.Clean does), so two spellings of one folder compare equal.
export function cleanPath(p: string): string {
  const out: string[] = []
  for (const part of p.split('/')) {
    if (part === '' || part === '.') continue
    if (part === '..') out.pop()
    else out.push(part)
  }
  return '/' + out.join('/')
}
const parent = (p: string) => (p === '/' ? '/' : p.slice(0, p.lastIndexOf('/')) || '/')

function formatTime(unix: number): string {
  const d = new Date(unix * 1000)
  const sameYear = d.getFullYear() === new Date().getFullYear()
  return new Intl.DateTimeFormat(getLang(), sameYear ? { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' } : { year: 'numeric', month: 'short', day: 'numeric' }).format(d)
}

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' })
// Folders first; then by name, or the newest first (byTime: "what was just
// made" — pages-1105 2.4).
const sortEntries = (list: FileEntry[], byTime = false) =>
  [...list].sort((a, b) =>
    (a.type === 'dir') !== (b.type === 'dir')
      ? (a.type === 'dir' ? -1 : 1)
      : (byTime ? b.mtime - a.mtime : 0) || collator.compare(a.name, b.name) || (a.name < b.name ? -1 : a.name > b.name ? 1 : 0))
const ORDER_KEY = 'corral.files.byTime'
const FILTER_FROM = 8 // (entries in a folder: more than this, and the filter shows)

function rowAtOffset(offsets: number[], y: number): number {
  let lo = 0
  let hi = offsets.length - 2
  if (hi < 0) return 0
  if (y <= 0) return 0
  while (lo < hi) {
    const mid = (lo + hi) >>> 1
    if (offsets[mid + 1] <= y) lo = mid + 1
    else hi = mid
  }
  return lo
}

function useCoarsePointer(): boolean {
  const [coarse, setCoarse] = useState(() =>
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(pointer: coarse), (any-pointer: coarse)').matches
      : false,
  )
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(pointer: coarse), (any-pointer: coarse)')
    const on = () => setCoarse(mq.matches)
    on()
    mq.addEventListener('change', on)
    return () => mq.removeEventListener('change', on)
  }, [])
  return coarse
}

function useFineDesktopPointer(coarse: boolean): boolean {
  const [fine, setFine] = useState(() =>
    !coarse &&
    typeof window !== 'undefined' &&
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(pointer: fine)').matches,
  )
  useEffect(() => {
    if (coarse) {
      setFine(false)
      return
    }
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(pointer: fine)')
    const on = () => setFine(mq.matches && !coarse)
    on()
    mq.addEventListener('change', on)
    return () => mq.removeEventListener('change', on)
  }, [coarse])
  return fine && !coarse
}

// Browse and change files on the session's host, over the terminal's own
// SSH connection. As a dialog; or in the chat page's dock (FilesBrowser).
export function FilesDialog(props: Props) {
  return <FilesPanel {...props} />
}

// The same in the dock's Files tab: no dialog round it, no close of its own;
// a text file looked at is shown in the tab (onFile), a picture as here or via onImage.
// pane: the conversation's — its folder is the "terminal's" asked for (null:
// none known, and none asked: never the focused pane's — review, 11-15); go:
// a new ask of the page (start or reveal), gone to here, not by a new browser
// (an upload going stays); active: its tab and page shown (a question of an
// upload waits for it: not over another page).
export function FilesBrowser(
  props: Omit<Props, 'onClose'> & {
    onFile: (path: string, size?: number) => void
    onImage?: (path: string, size?: number, group?: string[]) => void
    pinControl?: DockPinControl
    onRefresh?: () => void
    pane: string | null
    go: number
    active: boolean
    onUploadingChange?: (count: number) => void
  },
) {
  return (
    <FilesPanel
      {...props}
      insertTarget={props.insertTarget ?? 'composer'}
      onClose={() => {}}
      docked={{ onFile: props.onFile, onImage: props.onImage, pinControl: props.pinControl, onRefresh: props.onRefresh }}
    />
  )
}

function FilesPanel({
  sessionId,
  hostId,
  start,
  reveal,
  insertTarget = 'terminal',
  gitStatusByPath,
  onPath,
  onInsert,
  onQuoteSelection,
  onClose,
  docked,
  pane,
  go = 0,
  active = true,
  onUploadingChange,
}: Props & {
  docked?: {
    onFile: (path: string, size?: number) => void
    onImage?: (path: string, size?: number, group?: string[]) => void
    pinControl?: DockPinControl
    onRefresh?: () => void
  }
  pane?: string | null
  go?: number
  active?: boolean
  onUploadingChange?: (count: number) => void
}) {
  const toast = useToast()
  const coarse = useCoarsePointer()
  const fineDesktop = useFineDesktopPointer(coarse)
  const base = `/api/sessions/${sessionId}/files`
  const [path, setPath] = useState<string | null>(null)
  const [listing, setListing] = useState<FileListing | null>(null)
  const [listingN, setListingN] = useState(0) // (the navigation it is the answer of: see the mark's effect)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [retryingFromError, setRetryingFromError] = useState(false)
  const [hidden, setHidden] = useState(() => local.get(HIDDEN_KEY) === '1')
  // Narrowing the folder shown to the names with these letters (this folder
  // only, as listed: a cut-short listing says so); cleared on leaving it.
  // Debounced so typing into a 5000-entry folder stays smooth.
  const [filterInput, setFilterInput] = useState('')
  const [filterQ, setFilterQ] = useState('')
  useEffect(() => {
    if (filterInput === '') {
      setFilterQ('')
      return
    }
    const timer = window.setTimeout(() => setFilterQ(filterInput), FILTER_DEBOUNCE_MS)
    return () => window.clearTimeout(timer)
  }, [filterInput])
  const clearFilter = () => {
    setFilterInput('')
    setFilterQ('')
  }
  const [byTime, setByTime] = useState(() => local.get(ORDER_KEY) === '1')
  const crumbsRef = useRef<HTMLElement>(null)
  const listedPath = useRef<string | null>(null)
  const [editing, setEditing] = useState<string | null>(null) // the path being typed
  const [uploads, setUploads] = useState<Upload[]>([])
  const [dragOver, setDragOver] = useState(false)
  const [dialog, setDialog] = useState<React.ReactNode>(null)
  // Each dialog closes only itself: an operation that finishes late must not
  // close a dialog opened after its own was dismissed.
  const dialogId = useRef(0)
  const showDialog = (make: (close: () => void) => React.ReactNode) => {
    const id = ++dialogId.current
    setDialog(make(() => dialogId.current === id && setDialog(null)))
  }
  const [viewing, setViewing] = useState<{ path: string; dir: string } | null>(null) // a picture of the folder looked at
  const [reading, setReading] = useState<{ path: string; size?: number } | null>(null) // a text file of it read
  const [rowMenu, setRowMenu] = useState<RowMenuState | null>(null)
  const [bgMenu, setBgMenu] = useState<BgMenuState | null>(null)
  const [mkdirDraft, setMkdirDraft] = useState<InlineMkdirDraft | null>(null)
  const mkdirSeqRef = useRef(0)
  const mkdirScrolledSeqRef = useRef(0)
  // (A file looked at: a picture as one, anything else as text — the host says if it is.)
  const look = (dir: string, e: FileEntry) => {
    const full = join(dir, e.name)
    if (IMAGE_EXT.test(full)) {
      if (docked?.onImage) {
        const dirEntries =
          dir === path
            ? entries
            : opened[dir]?.entries
              ? shownKids(opened[dir].entries!)
              : []
        const group = dirEntries
          .filter((item) => item.type === 'file' && IMAGE_EXT.test(item.name))
          .map((item) => join(dir, item.name))
        docked.onImage(full, e.size, group.length > 1 ? group : undefined)
      } else {
        setViewing({ path: full, dir })
      }
    } else if (docked) docked.onFile(full, e.size)
    else setReading({ path: full, size: e.size })
  }
  const [question, setQuestion] = useState<React.ReactNode>(null) // the upload queue's, apart from the dialogs above
  const seq = useRef(0) // numbers navigations; only the latest one's answer is shown
  const settled = useRef(0) // the latest navigation that has finished
  const want = useRef<string | null>(null) // the folder the latest navigation is for (null: not known yet)
  const failedAt = useRef<string | null>(null) // the folder that did not open (what "retry" opens)
  const refreshAfter = useRef(false) // a change landed while a navigation was under way
  const fileInput = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLUListElement>(null)
  const uploadKey = useRef(0)
  const alive = useRef(true)
  const pathRef = useRef(path)
  pathRef.current = path
  const loadingRef = useRef(loading)
  loadingRef.current = loading
  const errorRef = useRef(error)
  errorRef.current = error
  const uploadsRef = useRef<Upload[]>([])
  uploadsRef.current = uploads
  const uploadingChangeRef = useRef(onUploadingChange)
  uploadingChangeRef.current = onUploadingChange
  const runningUploads = uploads.filter((u) => !u.error).length
  useEffect(() => {
    uploadingChangeRef.current?.(runningUploads)
  }, [runningUploads])
  useEffect(() => () => uploadingChangeRef.current?.(0), [])
  const pendingAsk = useRef<((ok: boolean) => void) | null>(null)
  // The file asked to be shown: marked while its folder is the one listed.
  // The folders opened in place under the one listed, as a tree (VS Code's
  // explorer): each by its full path, its listing fetched when opened.
  // Cleared on going to another folder; fetched again when it is reloaded.
  const [opened, setOpened] = useState<Record<string, Kid>>({})
  const openedRef = useRef(opened)
  openedRef.current = opened
  const kidSeq = useRef<Record<string, number>>({}) // (each folder's latest ask: numbered from kidN, never reused — review, 11-26)
  const kidN = useRef(0)
  const marked = reveal ? { dir: cleanPath(parent(reveal)), name: reveal.slice(reveal.lastIndexOf('/') + 1) } : null
  const markedSaid = useRef(false)
  const kept = useWhenGone()

  // Virtual list viewport metrics & roving keyboard focus.
  const [scrollTop, setScrollTop] = useState(0)
  const [listSize, setListSize] = useState<{ w: number; h: number }>({ w: 0, h: 600 })
  const [activeKey, setActiveKey] = useState<string | null>(null)
  const pendingFocusKey = useRef<string | null>(null)
  const parkedFocusKeyRef = useRef<string | null>(null)
  const listHadFocusRef = useRef(false)
  const focusListOnLoadRef = useRef(false)
  const typeAhead = useRef<{ buf: string; at: number }>({ buf: '', at: 0 })

  const offTransferRef = useRef<(() => void) | null>(null)
  useEffect(() => {
    alive.current = true
    kept.back()
    if (!offTransferRef.current) {
      offTransferRef.current = registerReloadBlocker('transfer', () => working.current || queue.current.length > 0)
    }
    // (Sent to a tab behind: kept — its uploads go on to their end, the queue with them; shown again, as left.
    // Let go from there, they stop then.)
    return () =>
      kept.gone(() => {
        // Late answers of this panel are ignored, uploads still running stop,
        // and a question left open counts as "no".
        alive.current = false
        seq.current++
        uploadsRef.current.forEach((u) => u.abort.abort())
        queue.current = []
        pendingAsk.current?.(false)
        offTransferRef.current?.()
        offTransferRef.current = null
      })
  }, [])

  // load lists a folder ('' is the home folder).
  const load = async (p: string, fallbackHome = false, n = ++seq.current, fromErrorRetry = false) => {
    want.current = p ? cleanPath(p) : null
    if (listRef.current && listRef.current.contains(document.activeElement)) {
      focusListOnLoadRef.current = true
    }
    setRetryingFromError(fromErrorRetry || !!errorRef.current)
    setLoading(true)
    setError('')
    setRowMenu(null)
    setBgMenu(null)
    try {
      const l = await api<FileListing>('GET', base + '?path=' + encodeURIComponent(p), undefined, { timeoutMs: 30000 })
      if (n !== seq.current) return
      want.current = l.path
      setRetryingFromError(false)
      setListing(l)
      setListingN(n)
      if (l.path !== listedPath.current) {
        setFilterInput('')
        setFilterQ('')
        setOpened({})
        openedRef.current = {}
        kidSeq.current = {}
        setMkdirDraft(null)
        setActiveKey(null)
        parkedFocusKeyRef.current = null
        setScrollTop(0)
      } else {
        prune(l.path, l)
        refetchKids(Object.keys(openedRef.current))
      }
      listedPath.current = l.path
      setPath(l.path)
      onPath(l.path)
      listRef.current?.scrollTo(0, 0)
    } catch (e) {
      if (n !== seq.current) return
      if (fallbackHome && e instanceof ApiError && (e.code === 'file_not_found' || e.code === 'not_a_folder' || e.code === 'permission_denied')) return load('', false, n)
      failedAt.current = p
      setRetryingFromError(false)
      const target = p ? cleanPath(p) : t('files.home')
      setError(t('files.openFailed', { path: target, reason: errorText(e) }))
    } finally {
      if (n === seq.current) {
        settled.current = n
        setLoading(false)
        // A change made meanwhile may not be in this answer.
        if (refreshAfter.current && alive.current && want.current) {
          refreshAfter.current = false
          void load(want.current)
        }
      }
    }
  }
  const reload = () => {
    if (!isCurrentDirReady(path, loading, error)) return
    docked?.onRefresh?.()
    void load(path!)
  }
  const collapseAllFolders = () => {
    if (Object.keys(openedRef.current).length === 0) return
    openedRef.current = {}
    setOpened({})
    setMkdirDraft((cur) => (cur && cur.parentDir !== pathRef.current ? null : cur))
  }
  const backToPrevious = () => {
    failedAt.current = null
    want.current = path
    setRetryingFromError(false)
    setError('')
  }

  // fetchKid lists a folder opened in the tree (only the latest ask of each is shown).
  const fetchKid = async (dir: string) => {
    const n = ++kidN.current
    kidSeq.current[dir] = n
    const put = (k: Kid) => setOpened((o) => (o[dir] ? { ...o, [dir]: k } : o)) // (closed meanwhile: stays closed)
    put({ ...openedRef.current[dir], loading: true })
    try {
      const l = await api<FileListing>('GET', base + '?path=' + encodeURIComponent(dir), undefined, { timeoutMs: 30000 })
      if (alive.current && kidSeq.current[dir] === n) {
        put({ entries: l.entries, truncated: l.truncated, loading: false })
        prune(dir, l)
      }
    } catch (e) {
      if (alive.current && kidSeq.current[dir] === n) put({ error: errorText(e), loading: false })
    }
  }
  // (Closed: the folders opened under it close with it.)
  const under = (key: string, dir: string) => key === dir || key.startsWith(dir === '/' ? '/' : dir + '/')
  const closeAll = (gone: string[]) => {
    if (gone.length === 0) return
    const keep = (k: string) => !gone.some((g) => under(k, g))
    openedRef.current = Object.fromEntries(Object.entries(openedRef.current).filter(([k]) => keep(k)))
    setOpened((o) => Object.fromEntries(Object.entries(o).filter(([k]) => keep(k))))
  }
  const closeKids = (dir: string) => closeAll([dir])
  // prune closes the folders opened under dir that its new listing no longer
  // has (gone or renamed from elsewhere): one of the name come back is listed
  // anew, not shown as it was (review, 11-26). A listing cut short says nothing of what it left out.
  const prune = (dir: string, l: FileListing) => {
    if (l.truncated) return
    const there = new Set(l.entries.filter((e) => e.type === 'dir').map((e) => join(dir, e.name)))
    closeAll(Object.keys(openedRef.current).filter((k) => k !== dir && parent(k) === dir && !there.has(k)))
  }
  // refetchKids lists the opened folders again, a few at a time: the host
  // serves a session only so many at once, and the rest would answer "busy" (review, 11-26).
  const refetchKids = (dirs: string[]) => {
    let i = 0
    const next = async (): Promise<void> => {
      while (i < dirs.length) {
        const d = dirs[i++]
        if (alive.current && openedRef.current[d]) await fetchKid(d)
      }
    }
    for (let k = 0; k < Math.min(3, dirs.length); k++) void next()
  }
  const toggleKid = (dir: string) => {
    if (openedRef.current[dir]) return closeKids(dir)
    setOpened((o) => ({ ...o, [dir]: { loading: true } }))
    openedRef.current = { ...openedRef.current, [dir]: { loading: true } }
    void fetchKid(dir)
  }

  // refresh shows a change made in dir, if the panel is (still) going there:
  // at once, or after the navigation under way.
  const refresh = (dir: string) => {
    if (!alive.current) return
    if (openedRef.current[dir]) void fetchKid(dir)
    // Where the navigation under way goes is not known yet: refresh after it.
    if (want.current === null) refreshAfter.current = true
    if (want.current !== dir) return
    if (settled.current !== seq.current) refreshAfter.current = true
    else void load(dir)
  }

  // goTerminalFolder opens the terminal's folder; it is a navigation of its
  // own, so a later one (home, a typed path…) wins over its late answer.
  const goTerminalFolder = async (quiet: boolean) => {
    const n = ++seq.current
    const from = pathRef.current
    want.current = null
    setLoading(true)
    let p = ''
    try {
      if (pane === null) throw new Error(t('files.noCwd')) // (no pane of its own known: not the focused one's)
      p = (await api<{ path: string }>('GET', base + '/cwd' + (pane ? '?pane=' + encodeURIComponent(pane) : ''), undefined, { timeoutMs: 15000 })).path
      if (!p && !quiet && n === seq.current) toast(t('files.noCwd'), true)
    } catch (e) {
      if (!quiet && n === seq.current) toast(errorText(e), true)
    }
    if (n !== seq.current) return
    if (p) return load(p, quiet, n)
    if (quiet) return load('', false, n)
    // Not available: the panel stays where it was (before the first listing
    // came, that is the home folder).
    if (from === null) return load('', false, n)
    want.current = from
    settled.current = n
    setLoading(false)
    if (refreshAfter.current) {
      refreshAfter.current = false
      void load(from)
    }
  }

  // (Another session's: listed from where it starts. Not as it is shown again from a tab behind — where it was gone to stays.)
  useEffectOnChange(() => {
    if (marked) void load(marked.dir, true)
    else if (start) void load(start, true)
    else void goTerminalFolder(true)
  }, [sessionId])
  // (Asked again, the browser kept: gone to, a file to show marked anew.)
  const went = useRef(go)
  useEffect(() => {
    if (went.current === go) return
    went.current = go
    markedSaid.current = false
    setFilterInput('')
    setFilterQ('') // (as a new browser would: the file asked for not filtered out)
    if (marked) void load(marked.dir, true)
    else if (start) void load(start, true)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [go])

  const markHere = !!marked && !!listing && listing.path === marked.dir
  const markedName = marked?.name
  const needle = filterQ.trim().toLowerCase()
  const entries = useMemo(() => {
    if (!listing) return []
    const filtered = listing.entries.filter(
      (e) => (hidden || !e.name.startsWith('.') || (markHere && e.name === markedName)) && (!needle || e.name.toLowerCase().includes(needle)),
    )
    return sortEntries(filtered, byTime)
  }, [listing, hidden, markHere, markedName, needle, byTime])

  const hiddenCount = useMemo(() => {
    if (!listing) return 0
    let count = 0
    for (const e of listing.entries) if (e.name.startsWith('.')) count++
    return count
  }, [listing])

  const filterable = !!listing && (Boolean(docked) || listing.entries.length > FILTER_FROM || filterInput.trim() !== '' || needle !== '')

  const shownKids = useCallback(
    (list: FileEntry[]) => sortEntries(list.filter((e) => hidden || !e.name.startsWith('.')), byTime),
    [hidden, byTime],
  )

  // Flatten root listing + any expanded tree branches + optional inline mkdir row
  // into one array for virtualisation.
  const flatRows = useMemo<FlatRow[]>(() => {
    if (!path || !listing) return []
    const out: FlatRow[] = []
    const appendLevel = (dir: string, list: FileEntry[], depth: number, parentKey: string | null) => {
      if (mkdirDraft && mkdirDraft.parentDir === dir) {
        out.push({ kind: 'mkdir', key: `${dir}/:mkdir`, dir, depth })
      }
      const n = list.length
      for (let i = 0; i < n; i++) {
        const e = list[i]
        const full = join(dir, e.name)
        out.push({ kind: 'entry', key: full, dir, entry: e, depth, parentKey, posInSet: i + 1, setSize: n })
        const kid = e.type === 'dir' ? opened[full] : undefined
        if (!kid) continue
        const inside = kid.entries ? shownKids(kid.entries) : []
        appendLevel(full, inside, depth + 1, full)
        if (kid.error) {
          out.push({ kind: 'note', key: full + '/:error', depth: depth + 1, dir: full, noteKind: 'error', text: kid.error })
        } else if (!kid.entries) {
          out.push({ kind: 'note', key: full + '/:loading', depth: depth + 1, dir: full, noteKind: 'loading' })
        } else if (inside.length === 0 && !hidden && kid.entries.length > 0 && !(mkdirDraft && mkdirDraft.parentDir === full)) {
          out.push({ kind: 'note', key: full + '/:hidden', depth: depth + 1, dir: full, noteKind: 'hidden', count: kid.entries.length })
        } else if (inside.length === 0 && !(mkdirDraft && mkdirDraft.parentDir === full)) {
          out.push({ kind: 'note', key: full + '/:empty', depth: depth + 1, dir: full, noteKind: 'empty' })
        }
        if (kid.truncated && kid.entries) {
          out.push({ kind: 'note', key: full + '/:cut', depth: depth + 1, dir: full, noteKind: 'cut', count: kid.entries.length })
        }
      }
    }
    appendLevel(path, entries, 0, null)
    return out
  }, [path, listing, entries, opened, shownKids, hidden, mkdirDraft])

  // Observe list container dimensions for virtual window & narrow-container row height.
  useLayoutEffect(() => {
    const el = listRef.current
    if (!el) return
    const update = () => {
      const h = el.clientHeight
      const w = el.clientWidth
      setListSize((prev) => (prev.w === w && prev.h === h ? prev : { w, h: h || prev.h }))
    }
    update()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(update)
    ro.observe(el)
    return () => ro.disconnect()
  }, [listing !== null, !!error])

  const entryRowH = computeFilesEntryRowHeight(coarse, fineDesktop, listSize.w)
  const noteRowH = computeFilesNoteRowHeight(coarse, fineDesktop)
  const mkdirRowH = computeFilesMkdirRowHeight(coarse, Boolean(mkdirDraft?.error))
  const { offsets, totalHeight } = useMemo(() => {
    const arr = new Array<number>(flatRows.length + 1)
    arr[0] = 0
    for (let i = 0; i < flatRows.length; i++) {
      const row = flatRows[i]
      arr[i + 1] = arr[i] + (row.kind === 'entry' ? entryRowH : row.kind === 'mkdir' ? mkdirRowH : noteRowH)
    }
    return { offsets: arr, totalHeight: arr[flatRows.length] }
  }, [flatRows, entryRowH, noteRowH, mkdirRowH])

  // Reset scrollTop when filter narrows list shorter than current scrollTop.
  useEffect(() => {
    const el = listRef.current
    if (!el) return
    if (el.scrollTop > totalHeight) {
      el.scrollTop = 0
      setScrollTop(0)
    }
  }, [totalHeight])

  const viewH = listSize.h > 0 ? listSize.h : 600
  const rawStart = rowAtOffset(offsets, scrollTop)
  const rawEnd = rowAtOffset(offsets, scrollTop + viewH) + 1
  const startIdx = Math.max(0, rawStart - VIRTUAL_OVERSCAN)
  const endIdx = Math.min(flatRows.length, rawEnd + VIRTUAL_OVERSCAN)
  const topPad = offsets[startIdx] ?? 0
  const bottomPad = Math.max(0, totalHeight - (offsets[endIdx] ?? totalHeight))

  // Active row index for roving tabindex (entire list = 1 Tab stop).
  // Always ensure a mounted/visible row holds tabIndex=0 even when the active row
  // is scrolled outside the virtual window, so Tab never skips the tree.
  const firstEntryIdx = useMemo(() => flatRows.findIndex((r) => r.kind === 'entry'), [flatRows])
  const activeIdx = useMemo(() => {
    if (activeKey) {
      const found = flatRows.findIndex((r) => r.kind === 'entry' && r.key === activeKey)
      if (found >= 0) return found
    }
    return firstEntryIdx
  }, [flatRows, activeKey, firstEntryIdx])

  const tabStopIdx = useMemo(() => {
    if (activeIdx >= startIdx && activeIdx < endIdx && flatRows[activeIdx]?.kind === 'entry') {
      return activeIdx
    }
    for (let i = Math.max(startIdx, rawStart); i < endIdx; i++) {
      if (flatRows[i]?.kind === 'entry') return i
    }
    for (let i = startIdx; i < endIdx; i++) {
      if (flatRows[i]?.kind === 'entry') return i
    }
    return -1
  }, [activeIdx, startIdx, endIdx, rawStart, flatRows])

  const scrollRowIntoView = useCallback(
    (idx: number, block: 'nearest' | 'center' = 'nearest') => {
      const el = listRef.current
      if (!el || idx < 0 || idx >= flatRows.length) return
      const rowTop = offsets[idx]
      const rowBot = offsets[idx + 1]
      const h = el.clientHeight || viewH
      let nextTop = el.scrollTop
      if (block === 'center') {
        nextTop = Math.max(0, rowTop - Math.floor((h - (rowBot - rowTop)) / 2))
      } else if (rowTop < el.scrollTop) {
        nextTop = rowTop
      } else if (rowBot > el.scrollTop + h) {
        nextTop = rowBot - h
      }
      if (nextTop !== el.scrollTop) {
        el.scrollTop = nextTop
        setScrollTop(nextTop)
      }
    },
    [flatRows.length, offsets, viewH],
  )

  // Keep the virtualized inline mkdir row scrolled into view even when started
  // inside a deeply nested subfolder below the current virtual window so
  // InlineMkdirRow mounts and receives focus reliably.
  useLayoutEffect(() => {
    if (!mkdirDraft || mkdirScrolledSeqRef.current === mkdirDraft.opSeq) return
    const idx = flatRows.findIndex((r) => r.kind === 'mkdir')
    if (idx < 0) return
    mkdirScrolledSeqRef.current = mkdirDraft.opSeq
    scrollRowIntoView(idx, 'nearest')
  }, [mkdirDraft, flatRows, scrollRowIntoView])

  const focusRow = useCallback(
    (idx: number, block: 'nearest' | 'center' = 'nearest') => {
      const row = flatRows[idx]
      if (!row || row.kind !== 'entry') return
      setActiveKey(row.key)
      pendingFocusKey.current = row.key
      scrollRowIntoView(idx, block)
      // If already mounted, focus synchronously as well.
      const existing = listRef.current?.querySelector<HTMLElement>(`[data-row-key="${CSS.escape(row.key)}"] .files-entry`)
      if (existing) {
        pendingFocusKey.current = null
        existing.focus({ preventScroll: true })
      }
    },
    [flatRows, scrollRowIntoView],
  )

  // Complete deferred focus once virtual slice mounts the newly active row,
  // and rescue focus if the currently focused row unmounts due to scrolling,
  // collapsing a folder, or entering a new directory (never let focus fall to body,
  // and never steal focus if the user moved it to another control).
  useLayoutEffect(() => {
    const key = pendingFocusKey.current
    if (key) {
      const btn = listRef.current?.querySelector<HTMLElement>(`[data-row-key="${CSS.escape(key)}"] .files-entry`)
      if (btn) {
        pendingFocusKey.current = null
        btn.focus({ preventScroll: true })
        return
      }
    }
    const overlayBusy = !!rowMenu || !!bgMenu || !!dialog || !!question || !!viewing || !!reading || editing !== null || mkdirDraft !== null
    if (overlayBusy || error || retryingFromError) return
    const activeEl = document.activeElement
    const parked = parkedFocusKeyRef.current
    if (parked && activeEl === listRef.current) {
      const btn = listRef.current?.querySelector<HTMLElement>(`[data-row-key="${CSS.escape(parked)}"] .files-entry`)
      if (btn) {
        parkedFocusKeyRef.current = null
        btn.focus({ preventScroll: true })
        return
      }
    }
    const droppedToBody = !activeEl || activeEl === document.body
    if (focusListOnLoadRef.current && !loading && listing !== null) {
      focusListOnLoadRef.current = false
      if (droppedToBody || listRef.current?.contains(activeEl)) {
        if (firstEntryIdx >= 0) {
          const targetRow = flatRows[firstEntryIdx]
          if (targetRow && targetRow.kind === 'entry') {
            setActiveKey(targetRow.key)
            const btn = listRef.current?.querySelector<HTMLElement>(`[data-row-key="${CSS.escape(targetRow.key)}"] .files-entry`)
            if (btn) {
              btn.focus({ preventScroll: true })
              return
            }
          }
        }
        listRef.current?.focus({ preventScroll: true })
      }
      return
    }
    if (listHadFocusRef.current && droppedToBody && listRef.current) {
      if (tabStopIdx >= 0 && flatRows[tabStopIdx]?.kind === 'entry') {
        const fallbackKey = flatRows[tabStopIdx].key
        setActiveKey(fallbackKey)
        const btn = listRef.current.querySelector<HTMLElement>(`[data-row-key="${CSS.escape(fallbackKey)}"] .files-entry`)
        if (btn) {
          btn.focus({ preventScroll: true })
          return
        }
      }
      listRef.current.focus({ preventScroll: true })
    }
  }, [startIdx, endIdx, activeKey, tabStopIdx, listingN, loading, listing, error, retryingFromError, firstEntryIdx, flatRows, rowMenu, bgMenu, dialog, question, viewing, reading, editing, mkdirDraft])

  // (A deep path: its end — where one is, and the pencil to edit it — in sight.)
  useLayoutEffect(() => {
    const el = crumbsRef.current
    if (el) el.scrollLeft = el.scrollWidth
  }, [path])
  // (Once listed: scrolled to; not there, said so, once.)
  useEffect(() => {
    if (!marked || !listing || markedSaid.current || listingN !== seq.current) return
    markedSaid.current = true
    // (Its folder not opened — gone, not allowed: the home folder instead, said so.)
    if (!markHere) return toast(t('files.revealGone', { dir: marked.dir }), true)
    const idx = flatRows.findIndex((r) => r.kind === 'entry' && r.depth === 0 && r.entry.name === marked.name)
    if (idx >= 0) {
      const row = flatRows[idx]
      setActiveKey(row.key)
      scrollRowIntoView(idx, 'center')
      requestAnimationFrame(() => {
        const el = listRef.current?.querySelector(`[data-name="${CSS.escape(marked.name)}"]`)
        el?.scrollIntoView({ block: 'center' })
      })
    } else {
      toast(t(listing.truncated ? 'files.revealCut' : 'files.notThere', { name: marked.name }), true)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [markHere, listing, listingN, loading])

  const toggleHidden = () => {
    setHidden((h) => {
      local.set(HIDDEN_KEY, h ? '0' : '1')
      return !h
    })
  }

  const saveHostFile = useDownload()
  const download = (dir: string, e: FileEntry) => saveHostFile(sessionId, join(dir, e.name))

  const dirReady = isCurrentDirReady(path, loading, error)
  const canUpload = canUploadInFilesDialog(path, loading, error)
  // Uploads wait in one queue and go one after another, each into the folder
  // shown when it was chosen; only one question is asked at a time.
  type Job = { key: number; file: File; dir: string; abort: AbortController }
  const queue = useRef<Job[]>([])
  const working = useRef(false)
  const upload = (files: File[]) => {
    const dir = pathRef.current
    if (!isCurrentDirReady(dir, loadingRef.current, errorRef.current) || dir === null || files.length === 0) return
    const jobs = files.map((file) => ({ key: ++uploadKey.current, file, dir, abort: new AbortController() }))
    queue.current.push(...jobs)
    setUploads((u) => [...u, ...jobs.map((j) => ({ key: j.key, name: j.file.name, progress: 0, abort: j.abort }))])
    if (!working.current) void work()
  }
  const work = async () => {
    working.current = true
    try {
      while (alive.current && queue.current.length > 0) await sendOne(queue.current.shift()!)
    } finally {
      working.current = false
    }
  }
  const sendOne = async ({ key, file: f, dir, abort }: Job) => {
    const set = (patch: Partial<Upload>) => setUploads((u) => u.map((x) => (x.key === key ? { ...x, ...patch } : x)))
    const drop = () => setUploads((u) => u.filter((x) => x.key !== key))
    const send = (overwrite: boolean) =>
      postFile(`${base}/upload?dir=${encodeURIComponent(dir)}&name=${encodeURIComponent(f.name)}${overwrite ? '&overwrite=1' : ''}`, f, (p) => set({ progress: p }), abort.signal)
    try {
      try {
        await send(false)
      } catch (e) {
        if (!(e instanceof ApiError && e.code === 'file_exists')) throw e
        if (!(await ask(t('files.replaceBody', { path: replaceFilePath(dir, f.name) }))) || abort.signal.aborted) return drop()
        set({ progress: 0 })
        await send(true)
      }
      drop()
      refresh(dir)
    } catch (e) {
      if (e instanceof ApiError && e.code === 'aborted') drop()
      else set({ error: e instanceof ApiError && e.code === 'bad_name' ? t('files.badName') : errorText(e) })
    }
  }

  const ask = (body: string) =>
    new Promise<boolean>((resolve) => {
      if (!alive.current) return resolve(false)
      let answered = false
      const answer = (ok: boolean) => {
        if (answered) return
        answered = true
        pendingAsk.current = null
        resolve(ok)
      }
      pendingAsk.current = answer
      setQuestion(
        <Confirm
          title={t('files.replaceTitle')}
          body={body}
          confirm={t('files.replace')}
          onConfirm={() => answer(true)}
          onClose={() => {
            setQuestion(null)
            answer(false)
          }}
        />,
      )
    })

  const nameDialog = (title: string, initial: string, action: string, submit: (name: string) => Promise<void>) =>
    showDialog((close) => <NameDialog title={title} initial={initial} action={action} onSubmit={submit} onClose={close} />)

  const startMkdir = (targetDir?: string) => {
    const dir = targetDir ?? pathRef.current
    if (!isCurrentDirReady(pathRef.current, loadingRef.current, errorRef.current) || !dir) return
    const existingEntries =
      dir === pathRef.current
        ? listing?.entries ?? []
        : openedRef.current[dir]?.entries ?? []
    const suggested = suggestUntitledFolderName(existingEntries.map((x) => x.name))
    if (dir !== pathRef.current && !openedRef.current[dir]) {
      setOpened((o) => ({ ...o, [dir]: { loading: true } }))
      openedRef.current = { ...openedRef.current, [dir]: { loading: true } }
      void fetchKid(dir)
    }
    const opSeq = ++mkdirSeqRef.current
    setMkdirDraft({ parentDir: dir, name: suggested, busy: false, error: '', opSeq })
    if (dir === pathRef.current && listRef.current) {
      listRef.current.scrollTop = 0
      setScrollTop(0)
    }
  }

  const submitInlineMkdir = async () => {
    const cur = mkdirDraft
    if (!cur || cur.busy) return
    const name = cur.name
    if (!name.trim() || name === '.' || name === '..' || name.includes('/')) {
      setMkdirDraft((d) => (d && d.opSeq === cur.opSeq ? { ...d, error: t('files.badName') } : d))
      return
    }
    const { parentDir, opSeq } = cur
    setMkdirDraft((d) => (d && d.opSeq === opSeq ? { ...d, busy: true, error: '' } : d))
    try {
      await api('POST', base + '/mkdir', { dir: parentDir, name })
      if (!alive.current) return
      setMkdirDraft((d) => (d && d.opSeq === opSeq ? null : d))
      setActiveKey(join(parentDir, name))
      refresh(parentDir)
    } catch (err) {
      if (!alive.current) return
      setMkdirDraft((d) => (d && d.opSeq === opSeq ? { ...d, busy: false, error: formatMkdirError(err) } : d))
    }
  }

  const mkdir = () => startMkdir(pathRef.current ?? undefined)
  // (dir: the folder it is in — the one listed, or one opened under it.)
  const rename = (dir: string, e: FileEntry) => {
    if (!isCurrentDirReady(pathRef.current, loadingRef.current, errorRef.current)) return
    nameDialog(t('files.rename'), e.name, t('files.rename'), async (name) => {
      await api('POST', base + '/rename', { path: join(dir, e.name), name })
      closeKids(join(dir, e.name))
      refresh(dir)
    })
  }
  const remove = (dir: string, e: FileEntry) => {
    if (!isCurrentDirReady(pathRef.current, loadingRef.current, errorRef.current)) return
    showDialog((close) =>
      <Confirm
        title={t('files.deleteTitle')}
        body={e.type === 'dir' && !e.link ? t('files.deleteFolderBody', { name: e.name }) : t('files.deleteBody', { name: e.name })}
        confirm={t('common.delete')}
        busyLabel={t('common.deleting')}
        danger
        onClose={close}
        onConfirm={async () => {
          await api('POST', base + '/delete', { path: join(dir, e.name) }, { timeoutMs: 150000 })
          closeKids(join(dir, e.name))
          refresh(dir)
        }}
      />,
    )
  }

  const insertLabel = t(insertTarget === 'composer' ? 'files.insertPathComposer' : 'files.insertPath')
  const items = (dir: string, e: FileEntry): MenuItem[] => {
    const full = join(dir, e.name)
    const ready = isCurrentDirReady(pathRef.current, loadingRef.current, errorRef.current)
    const isExpanded = e.type === 'dir' && !!opened[full]
    return [
      e.type === 'file' && previewable(e.name) ? { label: t(IMAGE_EXT.test(e.name) ? 'convo.path.view' : 'preview.item'), icon: IMAGE_EXT.test(e.name) ? <ImageIcon size={16} /> : <Eye size={16} />, disabled: !ready, onSelect: () => look(dir, e) } : null,
      e.type === 'dir'
        ? { label: t('files.open'), icon: <Folder size={16} />, disabled: !ready, onSelect: () => void load(full) }
        : e.type === 'file'
          ? { label: t('files.download'), icon: <Download size={16} />, disabled: !ready, onSelect: () => download(dir, e) }
          : null,
      e.type === 'dir'
        ? {
            label: isExpanded ? t('files.collapseFolder', { name: e.name }) : t('files.expandFolder', { name: e.name }),
            icon: isExpanded ? <ChevronDown size={16} /> : <ChevronRight size={16} />,
            disabled: !ready,
            onSelect: () => toggleKid(full),
          }
        : null,
      { label: insertLabel, icon: <SquareTerminal size={16} />, disabled: !ready, onSelect: () => leave(() => onInsert(full)) },
      {
        label: t('files.copyPath'),
        icon: <Copy size={16} />,
        disabled: !ready,
        onSelect: async () => {
          if (await copyText(full)) toast(t('common.copied'))
        },
      },
      { label: t('files.newFolder'), icon: <FolderPlus size={16} />, disabled: !ready, onSelect: () => startMkdir(e.type === 'dir' ? full : dir) },
      { label: t('files.rename'), icon: <Pencil size={16} />, separator: true, disabled: !ready, onSelect: () => rename(dir, e) },
      { label: t('common.delete'), icon: <Trash2 size={16} />, danger: true, disabled: !ready, onSelect: () => remove(dir, e) },
    ].filter(Boolean) as MenuItem[]
  }

  const bgMenuItems = (): MenuItem[] =>
    [
      { label: t('files.newFolder'), icon: <FolderPlus size={16} />, disabled: !dirReady, onSelect: mkdir },
      { label: t('files.upload'), icon: <Upload size={16} />, disabled: !canUpload, onSelect: () => fileInput.current?.click() },
      { label: t('files.refresh'), icon: <RotateCw size={16} />, separator: true, disabled: !dirReady, onSelect: reload },
      {
        label: t('files.showHidden'),
        icon: hidden ? <Check size={16} /> : <span className="menu-icon-space" />,
        checked: hidden,
        onSelect: toggleHidden,
      },
      { label: t('files.cwd'), icon: <LocateFixed size={16} />, onSelect: () => void goTerminalFolder(false) },
      path
        ? {
            label: t('files.copyPath'),
            icon: <Copy size={16} />,
            separator: true,
            onSelect: async () => {
              if (path && (await copyText(path))) toast(t('common.copied'))
            },
          }
        : null,
    ].filter(Boolean) as MenuItem[]

  const openRowMenu = (dir: string, entry: FileEntry, anchorEl: HTMLElement, triggerEl: HTMLElement) => {
    if (!isCurrentDirReady(pathRef.current, loadingRef.current, errorRef.current)) return
    setBgMenu(null)
    const full = join(dir, entry.name)
    if (rowMenu && join(rowMenu.dir, rowMenu.entry.name) === full && rowMenu.trigger === triggerEl) {
      setRowMenu(null)
      return
    }
    setRowMenu({ dir, entry, anchor: anchorEl.getBoundingClientRect(), at: 'below', sheet: isCoarseSheet(), trigger: triggerEl })
  }

  const submitPath = (ev: FormEvent) => {
    ev.preventDefault()
    // Spaces may belong to a name; only a pasted line break is dropped.
    const p = (editing ?? '').replace(/[\r\n]+$/, '')
    if (!p.startsWith('/')) return toast(t('files.absolutePath'), true)
    setEditing(null)
    void load(p)
  }

  const crumbs = path === null ? [] : path.split('/').filter(Boolean)

  // (Where an entry opened under the folder listed is, from it: said to a screen reader, as the
  // indent shows it — review, 11-26.)
  const rel = (p: string) => (path === '/' ? p.slice(1) : p.slice((path ?? '').length + 1))

  // Keyboard navigation on the virtualised file tree (L1).
  const onListKeyDown = (ev: ReactKeyboardEvent<HTMLUListElement>) => {
    // Only handle keyboard navigation for the tree container or row entry buttons;
    // never intercept Enter/Space/letters aimed at inline note buttons (Retry, Show hidden),
    // twisty buttons, row action buttons, or inputs.
    const target = ev.target as HTMLElement | null
    if (target && target !== ev.currentTarget && !target.closest('.files-entry')) return
    parkedFocusKeyRef.current = null
    const targetRowKey = target?.closest<HTMLElement>('.files-row')?.getAttribute('data-row-key')
    const curIdx = targetRowKey
      ? flatRows.findIndex((r) => r.kind === 'entry' && r.key === targetRowKey)
      : activeIdx
    if (flatRows.length === 0 || curIdx < 0) return
    const cur = flatRows[curIdx]
    if (!cur || cur.kind !== 'entry') return

    const nextEntryFrom = (from: number, dir: 1 | -1): number => {
      for (let i = from + dir; i >= 0 && i < flatRows.length; i += dir) {
        if (flatRows[i].kind === 'entry') return i
      }
      return -1
    }

    if (ev.key === 'ArrowDown') {
      ev.preventDefault()
      const next = nextEntryFrom(curIdx, 1)
      if (next >= 0) focusRow(next)
      return
    }
    if (ev.key === 'ArrowUp') {
      ev.preventDefault()
      const prev = nextEntryFrom(curIdx, -1)
      if (prev >= 0) focusRow(prev)
      return
    }
    if (ev.key === 'Home') {
      ev.preventDefault()
      if (firstEntryIdx >= 0) focusRow(firstEntryIdx)
      return
    }
    if (ev.key === 'End') {
      ev.preventDefault()
      for (let i = flatRows.length - 1; i >= 0; i--) {
        if (flatRows[i].kind === 'entry') {
          focusRow(i)
          break
        }
      }
      return
    }
    if (ev.key === 'PageDown' || ev.key === 'PageUp') {
      ev.preventDefault()
      const step = Math.max(1, Math.floor(viewH / entryRowH))
      const dir = ev.key === 'PageDown' ? 1 : -1
      let targetIdx = curIdx
      let moved = 0
      for (let i = curIdx + dir; i >= 0 && i < flatRows.length && moved < step; i += dir) {
        if (flatRows[i].kind === 'entry') {
          targetIdx = i
          moved++
        }
      }
      if (targetIdx !== curIdx) focusRow(targetIdx)
      return
    }
    if (ev.key === 'ArrowRight') {
      if (cur.entry.type === 'dir') {
        ev.preventDefault()
        if (!opened[cur.key]) {
          toggleKid(cur.key)
        } else {
          const child = nextEntryFrom(curIdx, 1)
          if (child >= 0 && flatRows[child].kind === 'entry' && flatRows[child].depth > cur.depth) focusRow(child)
        }
      }
      return
    }
    if (ev.key === 'ArrowLeft') {
      ev.preventDefault()
      if (cur.entry.type === 'dir' && opened[cur.key]) {
        toggleKid(cur.key)
      } else if (cur.parentKey) {
        const pIdx = flatRows.findIndex((r) => r.kind === 'entry' && r.key === cur.parentKey)
        if (pIdx >= 0) focusRow(pIdx)
      }
      return
    }
    if (ev.key === 'Enter') {
      ev.preventDefault()
      if (cur.entry.type === 'dir') {
        focusListOnLoadRef.current = true
        void load(cur.key)
      } else if (cur.entry.type === 'file' && previewable(cur.entry.name)) {
        look(cur.dir, cur.entry)
      } else {
        const btn = listRef.current?.querySelector<HTMLElement>(`[data-row-key="${CSS.escape(cur.key)}"] .files-entry`)
        if (btn) openRowMenu(cur.dir, cur.entry, btn, btn)
      }
      return
    }
    if ((ev.key === 'F10' && ev.shiftKey) || ev.key === 'ContextMenu') {
      ev.preventDefault()
      const rowEl = listRef.current?.querySelector<HTMLElement>(`[data-row-key="${CSS.escape(cur.key)}"]`)
      const entryBtn = rowEl?.querySelector<HTMLElement>('.files-entry')
      const moreBtn = rowEl?.querySelector<HTMLElement>('.files-more')
      if (entryBtn) openRowMenu(cur.dir, cur.entry, moreBtn ?? entryBtn, entryBtn)
      return
    }
    // Single-character type-ahead / first-letter jump (skips modifiers and Space).
    if (ev.key.length === 1 && ev.key !== ' ' && !ev.ctrlKey && !ev.metaKey && !ev.altKey) {
      const ch = ev.key.toLowerCase()
      const now = Date.now()
      const prev = typeAhead.current
      const sameRepeat = now - prev.at < 600 && prev.buf === ch
      const prefix = now - prev.at < 600 && !sameRepeat ? prev.buf + ch : ch
      typeAhead.current = { buf: prefix, at: now }
      const n = flatRows.length
      const startFrom = prefix.length === 1 ? curIdx + 1 : curIdx
      const findMatch = (needlePrefix: string, start: number) => {
        for (let offset = 0; offset < n; offset++) {
          const i = (start + offset) % n
          const r = flatRows[i]
          if (r.kind === 'entry' && r.entry.name.toLowerCase().startsWith(needlePrefix)) return i
        }
        return -1
      }
      let match = findMatch(prefix, startFrom)
      if (match < 0 && prefix.length > 1) {
        typeAhead.current = { buf: ch, at: now }
        match = findMatch(ch, curIdx + 1)
      }
      if (match >= 0) {
        ev.preventDefault()
        focusRow(match)
      }
    }
  }

  // Same-directory image group & file size for PictureDialog (M7).
  const pictureContext = useMemo(() => {
    if (!viewing) return null
    const dirEntries =
      viewing.dir === path
        ? entries
        : opened[viewing.dir]?.entries
          ? shownKids(opened[viewing.dir].entries!)
          : []
    const group: string[] = []
    let size: number | undefined
    for (const e of dirEntries) {
      if (e.type !== 'file' || !IMAGE_EXT.test(e.name)) continue
      const full = join(viewing.dir, e.name)
      group.push(full)
      if (full === viewing.path) size = e.size
    }
    return { group: group.length > 1 ? group : undefined, size }
  }, [viewing, path, entries, opened, shownKids])

  // Drag and drop is handled for the whole panel, its backdrop and the
  // layers it opens (React passes their events up through the portals), so
  // a drop never reaches the terminal page's own upload.
  const dragHandlers = {
    onDragOver: (e: React.DragEvent) => {
      e.stopPropagation()
      if (hasCorralFileDrag(e.dataTransfer)) return
      if (!e.dataTransfer.types.includes('Files')) return
      e.preventDefault()
      if (canUpload) {
        setDragOver(true)
      } else {
        e.dataTransfer.dropEffect = 'none'
        setDragOver(false)
      }
    },
    onDragLeave: (e: React.DragEvent) => {
      e.stopPropagation()
      if (!(e.relatedTarget instanceof Node) || !document.querySelector('.overlay')?.contains(e.relatedTarget)) setDragOver(false)
    },
    onDrop: (e: React.DragEvent) => {
      e.stopPropagation()
      setDragOver(false)
      if (hasCorralFileDrag(e.dataTransfer)) return
      const files = [...e.dataTransfer.files]
      if (files.length === 0) return
      e.preventDefault()
      if (!canUpload) return
      upload(files)
    },
  }

  // Leaving the panel stops the uploads still running: asked first.
  const leave = (goNext: () => void) => {
    const running = uploadsRef.current.filter((u) => !u.error).length
    if (running === 0) return goNext()
    showDialog((close) => (
      <Confirm
        title={t('files.leaveTitle')}
        body={running === 1 ? t('files.leaveBodyOne') : t('files.leaveBody', { n: running })}
        confirm={t('files.leaveConfirm')}
        danger
        onClose={close}
        onConfirm={goNext}
      />
    ))
  }
  const closePanel = () => leave(onClose)

  const renderFlatRow = (row: FlatRow, idx: number) => {
    if (row.kind === 'mkdir') {
      if (!mkdirDraft) return null
      return (
        <InlineMkdirRow
          key={`${row.key}:${mkdirDraft.opSeq}`}
          draft={mkdirDraft}
          depth={row.depth}
          rowHeight={mkdirRowH}
          onChange={(nextName) =>
            setMkdirDraft((d) => (d && d.opSeq === mkdirDraft.opSeq ? { ...d, name: nextName, error: '' } : d))
          }
          onSubmit={() => void submitInlineMkdir()}
          onCancel={() => setMkdirDraft(null)}
        />
      )
    }
    if (row.kind === 'note') {
      let body: React.ReactNode
      if (row.noteKind === 'error') {
        body = (
          <>
            <span className="files-tree-error">{row.text}</span>{' '}
            <button type="button" className="link-btn" onClick={() => void fetchKid(row.dir)}>{t('common.retry')}</button>
          </>
        )
      } else if (row.noteKind === 'loading') {
        body = t('common.loading')
      } else if (row.noteKind === 'hidden') {
        body = (
          <>
            {t('files.onlyHidden', { n: row.count ?? 0 })}{' '}
            <button type="button" className="link-btn" onClick={toggleHidden}>{t('files.showHidden')}</button>
          </>
        )
      } else if (row.noteKind === 'empty') {
        body = t('files.emptyShort')
      } else {
        body = t('files.truncated', { n: row.count ?? 0 })
      }
      return (
        <li key={row.key} role="presentation" className="files-row files-tree-note" style={{ '--depth': row.depth } as CSSProperties}>
          {body}
        </li>
      )
    }

    const e = row.entry
    const kid = e.type === 'dir' ? opened[row.key] : undefined
    const isActive = idx === activeIdx
    const isTabStop = idx === tabStopIdx
    const menuOpenHere = !!rowMenu && join(rowMenu.dir, rowMenu.entry.name) === row.key
    const gitStatus = gitStatusByPath?.get(row.key)
    const onDragStart = !coarse
      ? (ev: ReactDragEvent<HTMLButtonElement>) => {
          writeCorralFileDrag(ev.dataTransfer, {
            sessionId,
            hostId,
            fullPath: row.key,
            isDir: e.type === 'dir',
          })
        }
      : undefined
    return (
      <li
        key={row.key}
        role="treeitem"
        aria-level={row.depth + 1}
        aria-posinset={row.posInSet}
        aria-setsize={row.setSize}
        aria-expanded={e.type === 'dir' ? !!kid : undefined}
        aria-selected={isActive}
        className={'files-row' + (row.depth === 0 && markHere && e.name === markedName ? ' is-marked' : '')}
        data-name={row.depth === 0 ? e.name : undefined}
        data-row-key={row.key}
        style={{ '--depth': row.depth } as CSSProperties}
        onContextMenu={(ev) => {
          if (ev.shiftKey || ev.ctrlKey || ev.metaKey || ev.altKey) return
          if (!dirReady) return
          ev.preventDefault()
          ev.stopPropagation()
          setActiveKey(row.key)
          setBgMenu(null)
          const triggerEl = ev.currentTarget.querySelector<HTMLElement>('.files-entry') ?? ev.currentTarget
          setRowMenu({
            dir: row.dir,
            entry: e,
            anchor: new DOMRect(ev.clientX, ev.clientY, 0, 0),
            at: 'point',
            sheet: false,
            trigger: triggerEl,
          })
        }}
      >
        <EntryRowControls
          entry={e}
          where={row.depth > 0 ? rel(row.dir) : undefined}
          expanded={e.type === 'dir' ? !!kid : undefined}
          coarse={coarse}
          docked={Boolean(docked)}
          gitStatus={gitStatus}
          draggable={!coarse}
          onDragStart={onDragStart}
          tabIndex={isTabStop ? 0 : -1}
          onFocus={() => {
            parkedFocusKeyRef.current = null
            setActiveKey(row.key)
          }}
          onToggleExpand={() => toggleKid(row.key)}
          onEnter={() => void load(row.key)}
          onLook={e.type === 'file' && previewable(e.name) ? () => look(row.dir, e) : undefined}
          onMenu={(anchorEl, triggerEl) => openRowMenu(row.dir, e, anchorEl, triggerEl)}
          menuOpen={menuOpenHere}
        />
        <button
          type="button"
          className="icon-btn files-more"
          tabIndex={-1}
          disabled={!dirReady}
          aria-expanded={menuOpenHere}
          aria-haspopup="menu"
          aria-label={t('files.actionsFor', { name: row.depth > 0 ? rel(row.key) : e.name })}
          onClick={(ev) => {
            setActiveKey(row.key)
            openRowMenu(row.dir, e, ev.currentTarget, ev.currentTarget)
          }}
        >
          <MoreHorizontal size={16} />
        </button>
      </li>
    )
  }

  // (In the dock: its tab is its frame — no dialog, no close.)
  const Frame = docked ? DockFrame : Dialog
  return (
    <div className={'files-root' + (docked ? ' is-docked' : '')} {...dragHandlers}>
    <Frame
      title={t('files.title')}
      onClose={closePanel}
      wide
      hideTitle
      className="files-dialog"
    >
      {!docked && (
        <div className="files-head">
          <h2>{t('files.title')}</h2>
          <button className="icon-btn" onClick={closePanel} aria-label={t('common.close')}><X size={18} /></button>
        </div>
      )}

      {docked ? (
        <div className="files-dock-bar">
          {editing !== null ? (
            <form className="files-path-edit is-docked" onSubmit={submitPath}>
              <input
                className="input"
                value={editing}
                autoFocus
                spellCheck={false}
                autoCapitalize="off"
                autoCorrect="off"
                aria-label={t('files.path')}
                onChange={(e) => setEditing(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Escape' && !e.nativeEvent.isComposing) {
                    e.preventDefault()
                    e.stopPropagation()
                    setEditing(null)
                  }
                }}
              />
              <button className="btn btn-primary" type="submit">{t('files.go')}</button>
              <button className="btn" type="button" onClick={() => setEditing(null)}>{t('common.cancel')}</button>
            </form>
          ) : (
            <>
              <button
                type="button"
                className="icon-btn files-dock-act"
                onClick={() => path !== null && void load(parent(path))}
                disabled={path === null || path === '/' || loading}
                aria-label={t('files.up')}
                title={t('files.up')}
              >
                <ArrowUp size={14} aria-hidden="true" />
              </button>
              <nav className="files-crumbs is-docked" aria-label={t('files.path')} ref={crumbsRef}>
                <button type="button" className="crumb" onClick={() => void load('/')} disabled={path === null}>/</button>
                {crumbs.map((c, i) => {
                  const p = '/' + crumbs.slice(0, i + 1).join('/')
                  const last = i === crumbs.length - 1
                  return (
                    <span key={p} className="crumb-wrap">
                      {i > 0 && <span className="crumb-sep" aria-hidden="true">/</span>}
                      <button
                        type="button"
                        className="crumb"
                        aria-current={last ? 'location' : undefined}
                        onClick={() => (last ? setEditing(p) : void load(p))}
                        title={last ? t('files.editPath') : p}
                      >
                        {c}
                      </button>
                    </span>
                  )
                })}
              </nav>
              <div className="files-dock-tools">
                {docked.pinControl && (
                  <button
                    type="button"
                    className={'icon-btn files-dock-act' + (docked.pinControl.pinned ? ' is-on' : '')}
                    aria-pressed={docked.pinControl.pinned}
                    disabled={docked.pinControl.disabled}
                    onClick={docked.pinControl.onToggle}
                    aria-label={docked.pinControl.title}
                    title={docked.pinControl.title}
                  >
                    {docked.pinControl.pinned ? <PinOff size={14} aria-hidden="true" /> : <Pin size={14} aria-hidden="true" />}
                  </button>
                )}
                <button
                  type="button"
                  className="icon-btn files-dock-act"
                  onClick={mkdir}
                  disabled={!dirReady}
                  aria-label={t('files.newFolder')}
                  title={t('files.newFolder')}
                >
                  <FolderPlus size={14} aria-hidden="true" />
                </button>
                <button
                  type="button"
                  className="icon-btn files-dock-act"
                  onClick={() => fileInput.current?.click()}
                  disabled={!canUpload}
                  aria-label={t('files.upload')}
                  title={t('files.upload')}
                >
                  <Upload size={14} aria-hidden="true" />
                </button>
                <button
                  type="button"
                  className="icon-btn files-dock-act"
                  onClick={collapseAllFolders}
                  disabled={Object.keys(opened).length === 0}
                  aria-label={trOr('files.collapseAll', '全部收起', 'Collapse all')}
                  title={trOr('files.collapseAll', '全部收起', 'Collapse all')}
                >
                  <ChevronsDownUp size={14} aria-hidden="true" />
                </button>
                <button
                  type="button"
                  className="icon-btn files-dock-act"
                  onClick={reload}
                  disabled={!dirReady}
                  aria-label={t('files.refresh')}
                  title={t('files.refresh')}
                >
                  <RotateCw size={14} aria-hidden="true" />
                </button>
                <button
                  type="button"
                  className={'icon-btn files-dock-act' + (hidden ? ' is-on' : '')}
                  aria-pressed={hidden}
                  onClick={toggleHidden}
                  aria-label={t('files.showHidden')}
                  title={t('files.showHidden')}
                >
                  {hidden ? <Eye size={14} aria-hidden="true" /> : <EyeOff size={14} aria-hidden="true" />}
                </button>
              </div>
            </>
          )}
        </div>
      ) : (
        <>
          {editing !== null ? (
            <form className="files-path-edit" onSubmit={submitPath}>
              <input
                className="input"
                value={editing}
                autoFocus
                spellCheck={false}
                autoCapitalize="off"
                autoCorrect="off"
                aria-label={t('files.path')}
                onChange={(e) => setEditing(e.target.value)}
              />
              <button className="btn btn-primary" type="submit">{t('files.go')}</button>
              <button className="btn" type="button" onClick={() => setEditing(null)}>{t('common.cancel')}</button>
            </form>
          ) : (
            <nav className="files-crumbs" aria-label={t('files.path')} ref={crumbsRef}>
              <button className="crumb" onClick={() => void load('/')} disabled={path === null}>/</button>
              {crumbs.map((c, i) => {
                const p = '/' + crumbs.slice(0, i + 1).join('/')
                const last = i === crumbs.length - 1
                return (
                  <span key={p} className="crumb-wrap">
                    {i > 0 && <span className="crumb-sep" aria-hidden="true">/</span>}
                    <button className="crumb" aria-current={last ? 'location' : undefined} onClick={() => (last ? setEditing(p) : void load(p))} title={last ? t('files.editPath') : p}>
                      {c}
                    </button>
                  </span>
                )
              })}
              <button className="icon-btn crumb-edit" onClick={() => setEditing(path ?? '/')} aria-label={t('files.editPath')} title={t('files.editPath')}>
                <Pencil size={14} />
              </button>
            </nav>
          )}

          <div className="files-tools">
            <button className="icon-btn" onClick={() => path !== null && void load(parent(path))} disabled={path === null || path === '/' || loading} aria-label={t('files.up')} title={t('files.up')}>
              <ArrowUp size={18} />
            </button>
            <button className="icon-btn" onClick={() => void load('')} aria-label={t('files.home')} title={t('files.home')}>
              <House size={18} />
            </button>
            {/* (A phone's width: the less used ones go in the "⋯" menu, with words — ux1101 T35.) */}
            <button
              className="icon-btn files-tool-extra"
              onClick={async () => {
                await goTerminalFolder(false)
              }}
              aria-label={t('files.cwd')}
              title={t('files.cwd')}
            >
              <LocateFixed size={18} />
            </button>
            <button className="icon-btn files-tool-extra" onClick={reload} disabled={!dirReady} aria-label={t('files.refresh')} title={t('files.refresh')}>
              <RotateCw size={18} />
            </button>
            <div className="spacer" />
            {/* (One icon, on or off by its pressed state: ux1101 T36.) */}
            <button className="icon-btn files-tool-extra" aria-pressed={hidden} onClick={toggleHidden} aria-label={t('files.showHidden')} title={t('files.showHidden')}>
              {hidden ? <Eye size={18} /> : <EyeOff size={18} />}
            </button>
            <button className="icon-btn files-tool-extra" onClick={mkdir} disabled={!dirReady} aria-label={t('files.newFolder')} title={t('files.newFolder')}>
              <FolderPlus size={18} />
            </button>
            <Menu
              label={t('common.more')}
              items={() => [
                { label: t('files.cwd'), icon: <LocateFixed size={16} />, onSelect: () => void goTerminalFolder(false) },
                { label: t('files.refresh'), icon: <RotateCw size={16} />, disabled: !dirReady, onSelect: reload },
                { label: t('files.showHidden'), icon: hidden ? <Check size={16} /> : <span className="menu-icon-space" />, checked: hidden, onSelect: toggleHidden },
                { label: t('files.newFolder'), icon: <FolderPlus size={16} />, disabled: !dirReady, onSelect: mkdir },
              ]}
              button={(open, toggle) => (
                <button className="icon-btn files-tools-more" aria-expanded={open} aria-haspopup="menu" onClick={toggle} aria-label={t('common.more')} title={t('common.more')}>
                  <MoreHorizontal size={18} />
                </button>
              )}
            />
            <button className="btn files-upload" onClick={() => fileInput.current?.click()} disabled={!canUpload}>
              <Upload size={16} />
              <span className="files-upload-label">{t('files.upload')}</span>
            </button>
          </div>
        </>
      )}

      {filterable && !error && !(retryingFromError && loading) && (
        <div className={'files-filter' + (docked ? ' is-docked' : '')}>
          <label className="files-filter-box">
            <Search size={docked ? 13 : 15} aria-hidden="true" />
            <input type="search" value={filterInput} onChange={(e) => setFilterInput(e.target.value)} placeholder={t('files.filter')} aria-label={t('files.filter')} />
            {docked && filterInput && (
              <button
                type="button"
                className="files-filter-clear"
                onClick={clearFilter}
                aria-label={t('common.clearSearch')}
                title={t('common.clearSearch')}
              >
                <X size={12} aria-hidden="true" />
              </button>
            )}
          </label>
          <button
            type="button"
            className={'btn btn-ghost files-order' + (docked ? ' is-docked' : '')}
            aria-pressed={byTime}
            onClick={() => {
              setByTime(!byTime)
              local.set(ORDER_KEY, byTime ? '0' : '1')
            }}
            aria-label={t('files.byTime')}
            title={t('files.byTime')}
          >
            <Clock size={docked ? 13 : 15} aria-hidden="true" />
            {!docked && <> {t('files.byTimeShort')}</>}
          </button>
        </div>
      )}

      {uploads.length > 0 && (
        <ul className="files-uploads" aria-label={t('files.uploads')}>
          {uploads.map((u) => (
            <li key={u.key} className={u.error ? 'failed' : undefined}>
              <span className="files-upload-name">{u.name}</span>
              {u.error ? (
                <span className="files-upload-err">{u.error}</span>
              ) : (
                <span className="files-progress" role="progressbar" aria-label={t('files.uploadingName', { name: u.name })} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(u.progress * 100)}>
                  <i style={{ width: Math.round(u.progress * 100) + '%' }} />
                </span>
              )}
              <button
                className="icon-btn"
                aria-label={u.error ? t('common.close') : t('files.cancelUpload')}
                onClick={() => (u.error ? setUploads((l) => l.filter((x) => x.key !== u.key)) : u.abort.abort())}
              >
                <X size={16} />
              </button>
            </li>
          ))}
        </ul>
      )}

      <div
        className="files-body"
        onContextMenu={(ev) => {
          if (ev.shiftKey || ev.ctrlKey || ev.metaKey || ev.altKey) return
          if (!dirReady) return
          const target = ev.target as HTMLElement | null
          if (target?.closest('.files-row, input, textarea, [contenteditable="true"]')) return
          ev.preventDefault()
          setRowMenu(null)
          setBgMenu({
            anchor: new DOMRect(ev.clientX, ev.clientY, 0, 0),
            trigger: listRef.current,
          })
        }}
      >
        {error ? (
          <LoadError
            text={error}
            onRetry={() => void load(failedAt.current ?? path ?? '', false, ++seq.current, true)}
            extra={
              listing !== null && path !== null ? (
                <button type="button" className="btn btn-sm" onClick={backToPrevious}>
                  {t('files.backPrev')}
                </button>
              ) : undefined
            }
          />
        ) : listing === null || (retryingFromError && loading) ? (
          <p className="hint files-note">{t('common.loading')}</p>
        ) : (
          <>
            <ul
              role="tree"
              aria-label={t('files.title')}
              tabIndex={flatRows.length === 0 ? 0 : -1}
              className={'files-list' + (loading ? ' loading' : '')}
              style={{ '--files-row-h': `${entryRowH}px` } as CSSProperties}
              ref={listRef}
              onFocus={() => {
                listHadFocusRef.current = true
              }}
              onBlur={(ev) => {
                const next = ev.relatedTarget
                if (
                  next instanceof Node &&
                  next !== document.body &&
                  next !== document.documentElement &&
                  !ev.currentTarget.contains(next)
                ) {
                  listHadFocusRef.current = false
                  parkedFocusKeyRef.current = null
                }
              }}
              onScroll={(ev) => {
                const el = ev.currentTarget
                const nextTop = el.scrollTop
                const activeEl = document.activeElement
                if (activeEl instanceof HTMLElement && el.contains(activeEl)) {
                  listHadFocusRef.current = true
                  if (activeEl !== el) {
                    const nextRawStart = rowAtOffset(offsets, nextTop)
                    const nextRawEnd = rowAtOffset(offsets, nextTop + (el.clientHeight || viewH)) + 1
                    const nextStart = Math.max(0, nextRawStart - VIRTUAL_OVERSCAN)
                    const nextEnd = Math.min(flatRows.length, nextRawEnd + VIRTUAL_OVERSCAN)
                    const focusedKey = activeEl.closest<HTMLElement>('.files-row')?.getAttribute('data-row-key')
                    const focusedIdx = focusedKey ? flatRows.findIndex((r) => r.key === focusedKey) : -1
                    if (focusedIdx < 0 || focusedIdx < nextStart || focusedIdx >= nextEnd) {
                      if (focusedKey) parkedFocusKeyRef.current = focusedKey
                      // Park focus on the list container synchronously before React unmounts
                      // the scrolled-out row so focus never falls back to document.body.
                      el.focus({ preventScroll: true })
                    }
                  }
                }
                setScrollTop(nextTop)
              }}
              onKeyDown={onListKeyDown}
            >
              {topPad > 0 && <li aria-hidden="true" role="presentation" className="files-vspacer" style={{ height: topPad }} />}
              {flatRows.slice(startIdx, endIdx).map((row, i) => renderFlatRow(row, startIdx + i))}
              {bottomPad > 0 && <li aria-hidden="true" role="presentation" className="files-vspacer" style={{ height: bottomPad }} />}
            </ul>
            {entries.length === 0 && !(mkdirDraft && mkdirDraft.parentDir === path) && (
              <p className="hint files-note">
                {needle ? (
                  <>
                    {t(listing.truncated ? 'files.noMatchCut' : 'files.noMatch')}{' '}
                    <button className="link-btn" onClick={clearFilter}>{t('common.clearSearch')}</button>
                  </>
                ) : hiddenCount > 0 && !hidden ? (
                  // (The way to show them, here: not a description of where it is — ux1101 T38.)
                  <>
                    {t('files.onlyHidden', { n: hiddenCount })}{' '}
                    <button className="link-btn" onClick={toggleHidden}>{t('files.showHidden')}</button>
                  </>
                ) : (
                  t('files.empty')
                )}
              </p>
            )}
            {listing.truncated && <p className="hint files-note">{t('files.truncated', { n: listing.entries.length })}</p>}
          </>
        )}
        {dragOver && <div className="files-drop">{t('files.dropHint', { dir: path ?? '' })}</div>}
      </div>
    </Frame>
      {/* Outside the dialog, so opening it does not try to focus the picker. */}
      <input
        ref={fileInput}
        type="file"
        multiple
        hidden
        onChange={(e) => {
          const files = [...(e.target.files ?? [])]
          e.target.value = ''
          upload(files)
        }}
      />
      {active && rowMenu && (
        <MenuLayer
          label={rowMenu.entry.name}
          heading={rowMenu.entry.name}
          anchor={rowMenu.anchor}
          at={rowMenu.at}
          sheet={rowMenu.sheet}
          trigger={() => rowMenu.trigger}
          items={items(rowMenu.dir, rowMenu.entry)}
          onClose={() => setRowMenu(null)}
        />
      )}
      {active && bgMenu && (
        <MenuLayer
          label={path || t('files.title')}
          heading={path || t('files.title')}
          anchor={bgMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => bgMenu.trigger}
          items={bgMenuItems()}
          onClose={() => setBgMenu(null)}
        />
      )}
      {active && dialog}
      {active && question}
      {viewing && (
        <PictureDialog
          sid={sessionId}
          path={viewing.path}
          size={pictureContext?.size}
          group={pictureContext?.group}
          onGo={(next) => setViewing({ path: next, dir: viewing.dir })}
          onClose={() => setViewing(null)}
        />
      )}
      {reading && <TextPreview sid={sessionId} path={reading.path} size={reading.size} onClose={() => setReading(null)} onQuoteSelection={onQuoteSelection} />}
    </div>
  )
}

// The dock's frame for it, in place of the dialog: the same body, laid out in the tab.
function DockFrame({ children }: { title: string; onClose: () => void; wide?: boolean; hideTitle?: boolean; className?: string; children: React.ReactNode }) {
  return <div className="files-dialog files-docked">{children}</div>
}

function gitStatusClass(st: GitFileStatus): string {
  switch (st) {
    case 'M':
      return 'is-M'
    case 'A':
      return 'is-A'
    case '?':
      return 'is-Q'
    case 'D':
      return 'is-D'
    case 'U':
      return 'is-U'
    case 'R':
      return 'is-R'
  }
}

function InlineMkdirRow({
  draft,
  depth,
  rowHeight,
  onChange,
  onSubmit,
  onCancel,
}: {
  draft: InlineMkdirDraft
  depth: number
  rowHeight: number
  onChange: (name: string) => void
  onSubmit: () => void
  onCancel: () => void
}) {
  const inputRef = useRef<HTMLInputElement>(null)
  useEffect(() => {
    const el = inputRef.current
    if (!el) return
    el.focus()
    el.select()
  }, [draft.opSeq])

  return (
    <li
      role="presentation"
      className={'files-row files-mkdir-row' + (draft.error ? ' has-error' : '')}
      style={{ '--depth': depth, height: rowHeight } as CSSProperties}
    >
      <div className="files-mkdir-main">
        <span className="files-twisty-slot" aria-hidden="true" />
        <span className="files-icon dir" aria-hidden="true">
          <FolderPlus size={15} strokeWidth={1.85} />
        </span>
        <input
          ref={inputRef}
          type="text"
          className="files-mkdir-input"
          value={draft.name}
          disabled={draft.busy}
          spellCheck={false}
          autoCapitalize="off"
          autoCorrect="off"
          aria-label={t('files.newFolder')}
          aria-invalid={Boolean(draft.error) || undefined}
          onChange={(e) => onChange(e.target.value)}
          onKeyDown={(e) => {
            e.stopPropagation()
            if (e.nativeEvent.isComposing) return
            if (e.key === 'Enter') {
              e.preventDefault()
              onSubmit()
            } else if (e.key === 'Escape') {
              e.preventDefault()
              onCancel()
            }
          }}
        />
        <button
          type="button"
          className="icon-btn files-mkdir-act"
          disabled={draft.busy || !draft.name.trim()}
          aria-label={t('files.create')}
          title={t('files.create')}
          onClick={onSubmit}
        >
          <Check size={14} aria-hidden="true" />
        </button>
        <button
          type="button"
          className="icon-btn files-mkdir-act"
          disabled={draft.busy}
          aria-label={t('common.cancel')}
          title={t('common.cancel')}
          onClick={onCancel}
        >
          <X size={14} aria-hidden="true" />
        </button>
      </div>
      {draft.error && (
        <div className="files-mkdir-err" role="alert">
          {draft.error}
        </div>
      )}
    </li>
  )
}

// A folder expands in place on desktop (double-click enters), and enters
// directly on touch (with a separate 44px twisty button to expand inline).
// A previewable file opens on click; any other file opens its action menu.
function EntryRowControls({
  entry: e,
  where,
  expanded,
  coarse,
  docked,
  gitStatus,
  draggable,
  onDragStart,
  tabIndex,
  onFocus,
  onToggleExpand,
  onEnter,
  onLook,
  onMenu,
  menuOpen,
}: {
  entry: FileEntry
  where?: string
  expanded?: boolean
  coarse: boolean
  docked: boolean
  gitStatus?: GitFileStatus
  draggable?: boolean
  onDragStart?: (ev: ReactDragEvent<HTMLButtonElement>) => void
  tabIndex: number
  onFocus: () => void
  onToggleExpand: () => void
  onEnter: () => void
  onLook?: () => void
  onMenu: (anchorEl: HTMLElement, triggerEl: HTMLElement) => void
  menuOpen: boolean
}) {
  // Folders use semantic ochre/amber Lucide icons; files keep Corral's Material icons.
  const icon =
    e.type === 'dir' ? (
      expanded ? (
        <FolderOpen size={15} strokeWidth={1.85} />
      ) : (
        <Folder size={15} strokeWidth={1.85} />
      )
    ) : e.type === 'file' ? (
      <FileTypeIcon name={e.name} size={15} />
    ) : (
      <FileQuestion size={16} />
    )
  const body = (
    <>
      <span className="files-lead" aria-hidden="true">
        <span className={'files-icon' + (e.type === 'dir' ? ' dir' : '')}>{icon}</span>
      </span>
      <span className="files-name">
        <span className="files-label">{e.name}</span>
        {where && <span className="sr-only">{t('files.inFolder', { dir: where })}</span>}
        {e.link && <span className="files-link" aria-label={t('files.link')} title={t('files.link')}>↗</span>}
      </span>
      {gitStatus && (
        <span className={'files-git-st ' + gitStatusClass(gitStatus)} aria-label={`git ${gitStatus}`}>
          {gitStatus}
        </span>
      )}
      {!docked && (
        <span className="files-meta">
          {e.type === 'file' && <span className="tnum">{formatSize(e.size)}</span>}
          <span className="tnum">{formatTime(e.mtime)}</span>
        </span>
      )}
    </>
  )
  const twisty =
    e.type === 'dir' ? (
      <button
        type="button"
        className={'files-twisty-btn' + (expanded ? ' is-open' : '')}
        tabIndex={-1}
        aria-expanded={expanded}
        aria-label={t(expanded ? 'files.collapseFolder' : 'files.expandFolder', { name: e.name })}
        onClick={(ev) => {
          ev.stopPropagation()
          onFocus()
          onToggleExpand()
        }}
      >
        <span className={'files-twisty' + (expanded ? ' is-open' : '')} aria-hidden="true">
          <ChevronRight size={13} />
        </span>
      </button>
    ) : (
      <span className="files-twisty-slot" aria-hidden="true" />
    )

  if (e.type === 'dir') {
    return (
      <>
        {twisty}
        <button
          type="button"
          className="files-entry"
          tabIndex={tabIndex}
          aria-expanded={expanded}
          draggable={draggable}
          onDragStart={onDragStart}
          onFocus={onFocus}
          onClick={() => (coarse ? onEnter() : onToggleExpand())}
          onDoubleClick={coarse ? undefined : onEnter}
        >
          {body}
        </button>
      </>
    )
  }
  if (onLook) {
    return (
      <>
        {twisty}
        <button
          type="button"
          className="files-entry"
          tabIndex={tabIndex}
          draggable={draggable}
          onDragStart={onDragStart}
          onFocus={onFocus}
          onClick={onLook}
        >
          {body}
        </button>
      </>
    )
  }
  return (
    <>
      {twisty}
      <button
        type="button"
        className="files-entry"
        tabIndex={tabIndex}
        aria-expanded={menuOpen}
        aria-haspopup="menu"
        draggable={draggable}
        onDragStart={onDragStart}
        onFocus={onFocus}
        onClick={(ev) => onMenu(ev.currentTarget, ev.currentTarget)}
      >
        {body}
      </button>
    </>
  )
}

function NameDialog(props: { title: string; initial: string; action: string; onSubmit: (name: string) => Promise<void>; onClose: () => void }) {
  const [name, setName] = useState(props.initial)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const ref = useRef<HTMLInputElement>(null)
  useEffect(() => {
    // Select the name without its extension, as file managers do.
    const el = ref.current
    if (!el) return
    el.focus()
    const dot = props.initial.lastIndexOf('.')
    el.setSelectionRange(0, dot > 0 ? dot : props.initial.length)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    // Checked as typed: spaces at either end are a valid part of a name.
    const n = name
    if (!n.trim() || n === '.' || n === '..' || n.includes('/')) return setError(t('files.badName'))
    setBusy(true)
    try {
      await props.onSubmit(n)
      props.onClose()
    } catch (err) {
      setError(err instanceof ApiError && err.code === 'bad_name' ? t('files.badName') : errorText(err))
      setBusy(false)
    }
  }
  return (
    <Dialog title={props.title} onClose={props.onClose} icon={<PencilLine size={18} />}>
      <form className="form" onSubmit={submit}>
        <Field label={t('files.name')} htmlFor="files-name" error={error}>
          <input id="files-name" ref={ref} className="input" value={name} spellCheck={false} autoCapitalize="off" autoCorrect="off" onChange={(e) => setName(e.target.value)} />
        </Field>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={props.onClose}>{t('common.cancel')}</button>
          <button type="submit" className="btn btn-primary" disabled={busy || !name.trim()}>{props.action}</button>
        </div>
      </form>
    </Dialog>
  )
}
