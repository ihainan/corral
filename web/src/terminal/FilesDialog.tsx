import { useEffect, useLayoutEffect, useRef, useState, type FormEvent } from 'react'
import { useEffectOnChange, useWhenGone } from '../shown'
import { ArrowUp, Check, ChevronRight, Clock, Copy, Download, Eye, FileQuestion, Folder, FolderPlus, House, Image as ImageIcon, LocateFixed, MoreHorizontal, Pencil, PencilLine, RotateCw, Search, SquareTerminal, Trash2, Upload, X } from 'lucide-react'
import { FileTypeIcon } from './fileIcons'
import { api, ApiError, errorText, postFile, type FileEntry, type FileListing } from '../api'
import { getLang, t } from '../i18n'
import { Confirm, Dialog, Field, LoadError, Menu, copyText, useToast, type MenuItem } from '../components/ui'
import { local } from '../storage'
import { PictureDialog, useDownload } from './picture'
import { IMAGE_EXT, previewable, TextPreview } from './textPreview'

type Props = {
  sessionId: string
  start: string | null // where the panel was last time on this page
  reveal?: string // a file to show: its folder opened, it marked (over start)
  onPath: (p: string) => void
  onInsert: (path: string) => void // puts a path into the terminal (or the composer)
  onClose: () => void
}

type Kid = { entries?: FileEntry[]; truncated?: boolean; error?: string; loading: boolean }
type Upload = { key: number; name: string; progress: number; error?: string; abort: AbortController }

const HIDDEN_KEY = 'corral.files.hidden'

const join = (dir: string, name: string) => (dir === '/' ? '/' + name : dir + '/' + name)

export function canUploadInFilesDialog(path: string | null, loading: boolean): boolean {
  return path !== null && !loading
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

export function formatSize(n: number): string {
  if (n < 1024) return n + ' B'
  const units = ['KB', 'MB', 'GB', 'TB']
  let v = n / 1024
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return (v < 10 ? v.toFixed(1) : Math.round(v)) + ' ' + units[i]
}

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

// Browse and change files on the session's host, over the terminal's own
// SSH connection. As a dialog; or in the chat page's dock (FilesBrowser).
export function FilesDialog(props: Props) {
  return <FilesPanel {...props} />
}

// The same in the dock's Files tab: no dialog round it, no close of its own;
// a text file looked at is shown in the tab (onFile), a picture as here.
// pane: the conversation's — its folder is the "terminal's" asked for (null:
// none known, and none asked: never the focused pane's — review, 11-15); go:
// a new ask of the page (start or reveal), gone to here, not by a new browser
// (an upload going stays); active: its tab and page shown (a question of an
// upload waits for it: not over another page).
export function FilesBrowser(
  props: Omit<Props, 'onClose'> & { onFile: (path: string) => void; pane: string | null; go: number; active: boolean; onUploadingChange?: (count: number) => void },
) {
  return <FilesPanel {...props} onClose={() => {}} docked={{ onFile: props.onFile }} />
}

function FilesPanel({
  sessionId,
  start,
  reveal,
  onPath,
  onInsert,
  onClose,
  docked,
  pane,
  go = 0,
  active = true,
  onUploadingChange,
}: Props & { docked?: { onFile: (path: string) => void }; pane?: string | null; go?: number; active?: boolean; onUploadingChange?: (count: number) => void }) {
  const toast = useToast()
  const base = `/api/sessions/${sessionId}/files`
  const [path, setPath] = useState<string | null>(null)
  const [listing, setListing] = useState<FileListing | null>(null)
  const [listingN, setListingN] = useState(0) // (the navigation it is the answer of: see the mark's effect)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [hidden, setHidden] = useState(() => local.get(HIDDEN_KEY) === '1')
  // Narrowing the folder shown to the names with these letters (this folder
  // only, as listed: a cut-short listing says so); cleared on leaving it.
  const [filterQ, setFilterQ] = useState('')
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
  const [viewing, setViewing] = useState<string | null>(null) // a picture of the folder looked at
  const [reading, setReading] = useState<string | null>(null) // a text file of it read
  // (A file looked at: a picture as one, anything else as text — the host says if it is.)
  const look = (full: string) => (IMAGE_EXT.test(full) ? setViewing(full) : docked ? docked.onFile(full) : setReading(full))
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
  useEffect(() => {
    alive.current = true
    kept.back()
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
      })
  }, [])

  // load lists a folder ('' is the home folder).
  const load = async (p: string, fallbackHome = false, n = ++seq.current) => {
    want.current = p ? cleanPath(p) : null
    setLoading(true)
    setError('')
    try {
      const l = await api<FileListing>('GET', base + '?path=' + encodeURIComponent(p), undefined, { timeoutMs: 30000 })
      if (n !== seq.current) return
      want.current = l.path
      setListing(l)
      setListingN(n)
      if (l.path !== listedPath.current) {
        setFilterQ('')
        setOpened({})
        openedRef.current = {}
        kidSeq.current = {}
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
      setError(errorText(e))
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
  const reload = () => path !== null && load(path)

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
    setFilterQ('') // (as a new browser would: the file asked for not filtered out)
    if (marked) void load(marked.dir, true)
    else if (start) void load(start, true)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [go])

  const markHere = !!marked && !!listing && listing.path === marked.dir
  const needle = filterQ.trim().toLowerCase()
  const entries = listing
    ? sortEntries(listing.entries.filter((e) => (hidden || !e.name.startsWith('.') || (markHere && e.name === marked!.name)) && (!needle || e.name.toLowerCase().includes(needle))), byTime)
    : []
  const filterable = !!listing && (listing.entries.length > FILTER_FROM || needle !== '')
  // (A deep path: its end — where one is, and the pencil to edit it — in sight.)
  useLayoutEffect(() => {
    const el = crumbsRef.current
    if (el) el.scrollLeft = el.scrollWidth
  }, [path])
  // (Once listed: scrolled to; not there, said so, once.)
  useEffect(() => {
    // (Judged once the folder asked for is listed, or its asking is over: not on the
    // last folder's listing while the new one comes — review, 11-15.)
    // (Only against the answer of the latest navigation, as drawn: not while one is
    // under way — begun in this very commit by a new ask, or answered after its state
    // was drawn and before this ran (the refs say done, the listing drawn is the last
    // one's); not while it failed, its error shown over the last listing — the file
    // still to show, once Retry lists its folder. The same folder listed again too,
    // its filter cleared and its list back at its top. Review, 11-15.)
    if (!marked || !listing || markedSaid.current || listingN !== seq.current) return
    markedSaid.current = true
    // (Its folder not opened — gone, not allowed: the home folder instead, said so.)
    if (!markHere) return toast(t('files.revealGone', { dir: marked.dir }), true)
    const el = listRef.current?.querySelector(`[data-name="${CSS.escape(marked.name)}"]`)
    if (el) el.scrollIntoView({ block: 'center' })
    else toast(t(listing.truncated ? 'files.revealCut' : 'files.notThere', { name: marked.name }), true)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [markHere, listing, listingN, loading])
  const hiddenCount = listing ? listing.entries.length - listing.entries.filter((e) => !e.name.startsWith('.')).length : 0

  const toggleHidden = () => {
    setHidden((h) => {
      local.set(HIDDEN_KEY, h ? '0' : '1')
      return !h
    })
  }

  const saveHostFile = useDownload()
  const download = (dir: string, e: FileEntry) => saveHostFile(sessionId, join(dir, e.name))

  const canUpload = canUploadInFilesDialog(path, loading)
  // Uploads wait in one queue and go one after another, each into the folder
  // shown when it was chosen; only one question is asked at a time.
  type Job = { key: number; file: File; dir: string; abort: AbortController }
  const queue = useRef<Job[]>([])
  const working = useRef(false)
  const upload = (files: File[]) => {
    if (!canUpload || path === null || files.length === 0) return
    const jobs = files.map((file) => ({ key: ++uploadKey.current, file, dir: path, abort: new AbortController() }))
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

  const mkdir = () => {
    if (path === null) return
    const dir = path
    nameDialog(t('files.newFolder'), '', t('files.create'), async (name) => {
      await api('POST', base + '/mkdir', { dir, name })
      refresh(dir)
    })
  }
  // (dir: the folder it is in — the one listed, or one opened under it.)
  const rename = (dir: string, e: FileEntry) => {
    nameDialog(t('files.rename'), e.name, t('files.rename'), async (name) => {
      await api('POST', base + '/rename', { path: join(dir, e.name), name })
      closeKids(join(dir, e.name))
      refresh(dir)
    })
  }
  const remove = (dir: string, e: FileEntry) => {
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

  const items = (dir: string, e: FileEntry): MenuItem[] => {
    const full = join(dir, e.name)
    return [
      e.type === 'file' && previewable(e.name) ? { label: t(IMAGE_EXT.test(e.name) ? 'convo.path.view' : 'preview.item'), icon: IMAGE_EXT.test(e.name) ? <ImageIcon size={16} /> : <Eye size={16} />, onSelect: () => look(full) } : null,
      e.type === 'dir'
        ? { label: t('files.open'), icon: <Folder size={16} />, onSelect: () => void load(full) }
        : e.type === 'file'
          ? { label: t('files.download'), icon: <Download size={16} />, onSelect: () => download(dir, e) }
          : null,
      { label: t('files.insertPath'), icon: <SquareTerminal size={16} />, onSelect: () => leave(() => onInsert(full)) },
      {
        label: t('files.copyPath'),
        icon: <Copy size={16} />,
        onSelect: async () => {
          if (await copyText(full)) toast(t('common.copied'))
        },
      },
      { label: t('files.rename'), icon: <Pencil size={16} />, separator: true, onSelect: () => rename(dir, e) },
      { label: t('common.delete'), icon: <Trash2 size={16} />, danger: true, onSelect: () => remove(dir, e) },
    ].filter(Boolean) as MenuItem[]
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
  // rows draws an entry of dir, and under an opened folder what is in it, a level in.
  const shownKids = (list: FileEntry[]) => sortEntries(list.filter((e) => hidden || !e.name.startsWith('.')), byTime)
  const note = (key: string, depth: number, body: React.ReactNode) => (
    <li key={key} className="files-row files-tree-note" style={{ '--depth': depth } as React.CSSProperties}>{body}</li>
  )
  const rows = (dir: string, e: FileEntry, depth: number): React.ReactNode[] => {
    const full = join(dir, e.name)
    const kid = e.type === 'dir' ? opened[full] : undefined
    const out: React.ReactNode[] = [
      <li
        key={full}
        className={'files-row' + (depth === 0 && markHere && e.name === marked!.name ? ' is-marked' : '')}
        data-name={depth === 0 ? e.name : undefined}
        style={{ '--depth': depth } as React.CSSProperties}
      >
        <EntryButton
          entry={e}
          where={depth > 0 ? rel(dir) : undefined}
          expanded={e.type === 'dir' ? !!kid : undefined}
          items={() => items(dir, e)}
          onOpen={() => toggleKid(full)}
          onEnter={() => void load(full)}
          onLook={e.type === 'file' && previewable(e.name) ? () => look(full) : undefined}
        />
        <Menu
          label={e.name}
          heading={e.name}
          items={() => items(dir, e)}
          button={(open, toggle) => (
            <button className="icon-btn files-more" aria-expanded={open} aria-label={t('files.actionsFor', { name: depth > 0 ? rel(full) : e.name })} onClick={toggle}>
              <MoreHorizontal size={18} />
            </button>
          )}
        />
      </li>,
    ]
    if (!kid) return out
    const inside = kid.entries ? shownKids(kid.entries) : []
    for (const c of inside) out.push(...rows(full, c, depth + 1))
    if (kid.error) {
      out.push(note(full + '/:error', depth + 1, <>
        <span className="files-tree-error">{kid.error}</span>{' '}
        <button className="link-btn" onClick={() => void fetchKid(full)}>{t('common.retry')}</button>
      </>))
    } else if (!kid.entries) out.push(note(full + '/:loading', depth + 1, t('common.loading')))
    else if (inside.length === 0 && !hidden && kid.entries.length > 0) {
      out.push(note(full + '/:hidden', depth + 1, <>
        {t('files.onlyHidden', { n: kid.entries.length })}{' '}
        <button className="link-btn" onClick={toggleHidden}>{t('files.showHidden')}</button>
      </>))
    } else if (inside.length === 0) out.push(note(full + '/:empty', depth + 1, t('files.emptyShort')))
    if (kid.truncated) out.push(note(full + '/:cut', depth + 1, t('files.truncated', { n: kid.entries!.length })))
    return out
  }

  // Drag and drop is handled for the whole panel, its backdrop and the
  // layers it opens (React passes their events up through the portals), so
  // a drop never reaches the terminal page's own upload.
  const dragHandlers = {
    onDragOver: (e: React.DragEvent) => {
      e.stopPropagation()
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
      const files = [...e.dataTransfer.files]
      if (files.length === 0) return
      e.preventDefault()
      if (!canUpload) return
      upload(files)
    },
  }

  // Leaving the panel stops the uploads still running: asked first.
  const leave = (go: () => void) => {
    const running = uploadsRef.current.filter((u) => !u.error).length
    if (running === 0) return go()
    showDialog((close) => (
      <Confirm
        title={t('files.leaveTitle')}
        body={running === 1 ? t('files.leaveBodyOne') : t('files.leaveBody', { n: running })}
        confirm={t('files.leaveConfirm')}
        danger
        onClose={close}
        onConfirm={go}
      />
    ))
  }
  const closePanel = () => leave(onClose)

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
        <button className="icon-btn" onClick={() => path !== null && void load(parent(path))} disabled={path === null || path === '/'} aria-label={t('files.up')} title={t('files.up')}>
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
        <button className="icon-btn files-tool-extra" onClick={reload} disabled={path === null} aria-label={t('files.refresh')} title={t('files.refresh')}>
          <RotateCw size={18} />
        </button>
        <div className="spacer" />
        {/* (One icon, on or off by its pressed state: ux1101 T36.) */}
        <button className="icon-btn files-tool-extra" aria-pressed={hidden} onClick={toggleHidden} aria-label={t('files.showHidden')} title={t('files.showHidden')}>
          <Eye size={18} />
        </button>
        <button className="icon-btn files-tool-extra" onClick={mkdir} disabled={path === null} aria-label={t('files.newFolder')} title={t('files.newFolder')}>
          <FolderPlus size={18} />
        </button>
        <Menu
          label={t('common.more')}
          items={() => [
            { label: t('files.cwd'), icon: <LocateFixed size={16} />, onSelect: () => void goTerminalFolder(false) },
            { label: t('files.refresh'), icon: <RotateCw size={16} />, disabled: path === null, onSelect: reload },
            { label: t('files.showHidden'), icon: hidden ? <Check size={16} /> : <span className="menu-icon-space" />, checked: hidden, onSelect: toggleHidden },
            { label: t('files.newFolder'), icon: <FolderPlus size={16} />, disabled: path === null, onSelect: mkdir },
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

      {filterable && (
        <div className="files-filter">
          <label className="files-filter-box">
            <Search size={15} aria-hidden="true" />
            <input type="search" value={filterQ} onChange={(e) => setFilterQ(e.target.value)} placeholder={t('files.filter')} aria-label={t('files.filter')} />
          </label>
          <button
            type="button"
            className="btn btn-ghost files-order"
            aria-pressed={byTime}
            onClick={() => {
              setByTime(!byTime)
              local.set(ORDER_KEY, byTime ? '0' : '1')
            }}
            title={t('files.byTime')}
          >
            <Clock size={15} /> {t('files.byTimeShort')}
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

      <div className="files-body">
        {error ? (
          <LoadError text={error} onRetry={() => void load(failedAt.current ?? path ?? '')} />
        ) : listing === null ? (
          <p className="hint files-note">{t('common.loading')}</p>
        ) : (
          <>
            <ul className={'files-list' + (loading ? ' loading' : '')} ref={listRef}>
              {entries.flatMap((e) => rows(path!, e, 0))}
            </ul>
            {entries.length === 0 && (
              <p className="hint files-note">
                {needle ? (
                  <>
                    {t(listing.truncated ? 'files.noMatchCut' : 'files.noMatch')}{' '}
                    <button className="link-btn" onClick={() => setFilterQ('')}>{t('common.clearSearch')}</button>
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
      {active && dialog}
      {active && question}
      {viewing && <PictureDialog sid={sessionId} path={viewing} onClose={() => setViewing(null)} />}
      {reading && <TextPreview sid={sessionId} path={reading} onClose={() => setReading(null)} />}
    </div>
  )
}

// The dock's frame for it, in place of the dialog: the same body, laid out in the tab.
function DockFrame({ children }: { title: string; onClose: () => void; wide?: boolean; hideTitle?: boolean; className?: string; children: React.ReactNode }) {
  return <div className="files-dialog files-docked">{children}</div>
}

// A folder opens; a file that can be looked at is (onLook); any other shows
// what can be done with it (as its ⋯ does for every one).
// A folder opens in place (onOpen: shown or hidden, under it), gone into with
// a double click or its menu's Open (onEnter); ← and → close and open it.
function EntryButton({ entry: e, where, expanded, items, onOpen, onEnter, onLook }: { entry: FileEntry; where?: string; expanded?: boolean; items: () => MenuItem[]; onOpen: () => void; onEnter: () => void; onLook?: () => void }) {
  // (Of its kind, by its name, as VS Code draws it; one of no known kind — a link to nothing — as before.)
  const icon = e.type === 'dir' || e.type === 'file' ? <FileTypeIcon name={e.name} dir={e.type === 'dir'} /> : <FileQuestion size={18} />
  const body = (
    <>
      <span className="files-lead" aria-hidden="true">
        <span className={'files-twisty' + (expanded ? ' is-open' : '')}>{e.type === 'dir' && <ChevronRight size={14} />}</span>
        <span className={'files-icon' + (e.type === 'dir' ? ' dir' : '')}>{icon}</span>
      </span>
      <span className="files-name">
        <span className="files-label">{e.name}</span>
        {where && <span className="sr-only">{t('files.inFolder', { dir: where })}</span>}
        {e.link && <span className="files-link" aria-label={t('files.link')} title={t('files.link')}>↗</span>}
      </span>
      <span className="files-meta">
        {e.type === 'file' && <span className="tnum">{formatSize(e.size)}</span>}
        <span className="tnum">{formatTime(e.mtime)}</span>
      </span>
    </>
  )
  if (e.type === 'dir') {
    return (
      <button
        className="files-entry"
        aria-expanded={expanded}
        onClick={onOpen}
        onDoubleClick={onEnter}
        onKeyDown={(ev) => {
          if ((ev.key === 'ArrowRight' && !expanded) || (ev.key === 'ArrowLeft' && expanded)) {
            ev.preventDefault()
            onOpen()
          }
        }}
      >
        {body}
      </button>
    )
  }
  if (onLook) return <button className="files-entry" onClick={onLook}>{body}</button>
  return (
    <Menu
      label={e.name}
      heading={e.name}
      items={items}
      button={(open, toggle) => (
        <button className="files-entry" aria-expanded={open} aria-haspopup="menu" onClick={toggle}>
          {body}
        </button>
      )}
    />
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
