// The Changes view: what the agent's folder has changed, file by file with
// each file's diff (GET …/git/changes, read on the host as the session
// card's git is: read only, the pane's own folder). Uncommitted — the
// working tree against HEAD, staged or not, with the files git does not
// track listed — or, where the card knows the remote's default branch,
// against it from where the branch left it (the card's "against" counts).
// Opened from those counts on the card. A file's diff folds: one too long
// starts folded, as do those past a first screenful or so of lines; one
// the host's cap left out is read alone on asking.
import { useEffectOnChange } from '../shown'
import { useEffect, useMemo, useRef, useState } from 'react'
import { Check, ChevronDown, ChevronLeft, ChevronRight, Copy, Eye, FileText, FolderOpen, GitCompareArrows, Info, MessageSquare, MessageSquarePlus, Pencil, Plus, RotateCw, Send, TextCursorInput, Trash2, Users } from 'lucide-react'
import { api, ApiError } from '../api'
import { t, type I18nKey, getLang } from '../i18n'
import { Dialog, DialogHead, HeadTool, Menu, MenuLayer, copyText, useMedia, useToast, type MenuItem } from '../components/ui'
import { isDark, usePrefs } from '../prefs'
import type { ConvoHunk } from './conversation'
import type { ConversationSendOutcome } from './conversationSend'
import { Hunks, type HunkLineInfo } from './hunks'
import { MAX_SEND_TEXT, utf8ByteLength } from './sendText'
import {
  canMarkDiffFileViewed,
  computeDiffFileFingerprint,
  diffViewedScopeKey,
  diffViewedStore,
  type DiffFileViewedState,
} from './diffViewed'
import {
  collectDiffLines,
  formatReviewCommentsMessage,
  reconcileReviewComments,
  removeReviewComment,
  REVIEW_COMMENTS_EVENT,
  reviewCommentScopeKey,
  reviewCommentSideKey,
  reviewCommentStore,
  sortReviewComments,
  upsertReviewComment,
  type ReviewComment,
  type ReviewCommentScope,
} from './reviewComments'

export type ChangesAgainst = 'work' | 'base'

export interface ReviewPeerTarget {
  key: string
  title: string
  program?: string
  onDeliver: (text: string) => Promise<ConversationSendOutcome>
}

export interface ChangesReviewSend {
  onSend: (text: string) => Promise<ConversationSendOutcome>
  onInsertDraft?: (text: string) => void
  sameDirPeers?: readonly ReviewPeerTarget[]
  onNewReviewAgent?: (text: string) => void
  disabledReason?: string | null
  sending?: boolean
}

type ChangedFile = {
  path: string
  from?: string
  status: string
  add: number
  del: number
  binary?: boolean
  hunks?: ConvoHunk[]
  cut?: boolean
  omitted?: boolean
}
type Changes = {
  repo: boolean
  reason?: string
  root?: string
  base?: string
  files: ChangedFile[]
  more?: boolean
  untracked?: string[]
  untracked_more?: boolean
}

// What can be done with a file of it, on its host: looked at, its folder
// shown (absolute paths, the repository's top before them).
export type ChangesActs = { view?: (path: string) => void; open?: (dir: string) => void; reveal?: (path: string) => void }

// (A file of more lines than this starts folded; so do all after the first this many lines shown.)
const FOLD_LINES = 400
const OPEN_LINES = 2000
const STATUS = new Set(['A', 'M', 'D', 'R', 'C', 'T', 'U'])

const lineCount = (f: ChangedFile) => f.hunks?.reduce((n, h) => n + h.lines.length, 0) ?? 0
const parentDirOf = (p: string) => {
  const clean = p.replace(/\/+$/, '')
  const i = clean.lastIndexOf('/')
  return i <= 0 ? '/' : clean.slice(0, i)
}

function reasonText(r: string, base?: string): string {
  switch (r) {
    case 'nodir':
      return t('card.noDir')
    case 'nogit':
      return t('card.noGit')
    case 'norepo':
      return t('card.noRepo')
    case 'oldgit':
      return t('card.oldGit')
    case 'notimeout':
      return t('gch.err.notimeout')
    case 'partial':
      return t('gch.err.partial')
    case 'nobase':
      return t('gch.err.nobase', { base: base ?? '' })
  }
  return t('gch.err.failed')
}
const failText = (e: unknown) => (e instanceof ApiError ? (e.code === 'busy' ? t('card.gitBusy') : e.code === 'timeout' ? t('gch.err.timeout') : t('gch.err.failed')) : t('gch.err.failed'))

function Counts({ add, del }: { add: number; del: number }) {
  return (
    <span className="gch-counts">
      <span className="gch-add">+{add}</span> <span className="gch-del">−{del}</span>
    </span>
  )
}

// What the view reads and keeps (the dialog's and the dock's tab alike):
// one reading of the changes, against the working tree or the base, each
// file's fold and the files read alone.
export function useChanges(sid: string, pane: string, start: ChangesAgainst) {
  // (Asked as it was chosen, the base known yet or not — the host finds the base
  // itself; a folder with none says so, and the working tree is shown instead.)
  const [against, setAgainst] = useState<ChangesAgainst>(start)
  const [read, setRead] = useState<Changes | null>(null)
  useEffect(() => {
    if (against === 'base' && read && !read.repo && read.reason === 'nobase') setAgainst('work')
  }, [against, read])
  const [error, setError] = useState('')
  const [again, setAgain] = useState(0)
  // (Each file's fold, by path, once the person has opened or folded it; files read alone.
  // Maps, not objects: a file may be named "__proto__" — review, 11-15.)
  const [folded, setFolded] = useState<Map<string, boolean>>(() => new Map())
  const [alone, setAlone] = useState<Map<string, ChangedFile | 'loading' | string>>(() => new Map())
  const put = <V,>(set: (f: (m: Map<string, V>) => Map<string, V>) => void, k: string, v: V) => set((m) => new Map(m).set(k, v))
  // (A file read alone answers into the reading it was asked in, not a later one — another tab's.)
  const gen = useRef(0)
  // (What was folded and read alone is of these changes: let go when they are others, not as shown again from a tab behind.)
  useEffectOnChange(() => {
    setRead(null)
    setFolded(new Map())
    setAlone(new Map())
  }, [sid, pane, against, again])
  // (Which reading each file read alone was asked in.)
  const aloneOf = useRef(new Map<string, number>())
  useEffect(() => {
    const g = ++gen.current
    const ctl = new AbortController()
    const older = (m: Map<string, ChangedFile | 'loading' | string>, only?: 'loading') => {
      const keep = [...m].filter(([p, v]) => aloneOf.current.get(p) === g || (only && v !== only))
      return keep.length === m.size ? m : new Map(keep)
    }
    setError('')
    api<Changes>('GET', `/api/sessions/${sid}/git/changes?` + new URLSearchParams({ pane, against }).toString(), undefined, { signal: ctl.signal, timeoutMs: 25000 }).then(
      (c) => {
        if (ctl.signal.aborted) return
        setRead(c)
        // (Read again — shown again from a tab behind —: a file read alone is of the last reading, maybe older
        // than this one, and one asked then is answered into nothing: read alone again on asking — review 6.)
        setAlone((m) => older(m)) // (not one asked since this reading began: it is of it — review 7)
      },
      (e) => {
        if (ctl.signal.aborted) return
        setError(failText(e))
        setAlone((m) => older(m, 'loading'))
      },
    )
    return () => ctl.abort()
  }, [sid, pane, against, again])
  const files = useMemo(
    () =>
      (read?.files ?? []).map((f) => {
        const a = alone.get(f.path)
        // (Its diff from the file read alone; what it is and its counts the list's, the newer — review 8.)
        return typeof a === 'object' ? { ...f, hunks: a.hunks, cut: a.cut, binary: a.binary, omitted: a.omitted } : f
      }),
    [read, alone],
  )
  // Which start folded: the long, and those past the first lines shown.
  const foldAtFirst = useMemo(() => {
    const out = new Map<string, boolean>()
    let shown = 0
    for (const f of read?.files ?? []) {
      const n = lineCount(f)
      const fold = n > FOLD_LINES || (n > 0 && shown + n > OPEN_LINES)
      out.set(f.path, fold)
      if (!fold) shown += n
    }
    return out
  }, [read])
  // (A renamed file asked for with the name it had, so git reads it as the
  // rename it is; only its diff taken from the answer — what it is and its
  // counts stay the list's: review, 11-15.)
  const loadAlone = (f0: ChangedFile) => {
    const n = gen.current
    const path = f0.path
    aloneOf.current.set(path, n)
    put(setAlone, path, 'loading')
    const q = new URLSearchParams({ pane, against, path })
    if (f0.from) q.set('from', f0.from)
    api<Changes>('GET', `/api/sessions/${sid}/git/changes?` + q.toString(), undefined, { timeoutMs: 25000 }).then(
      (c) => {
        if (n !== gen.current) return
        const f = c.files.find((x) => x.path === path)
        put(setAlone, path, f ? { ...f0, hunks: f.hunks, cut: f.cut, binary: f.binary, omitted: f.omitted } : t('gch.goneNow'))
        put(setFolded, path, false)
      },
      (e) => n === gen.current && put(setAlone, path, failText(e)),
    )
  }
  const add = files.reduce((n, f) => n + f.add, 0)
  const del = files.reduce((n, f) => n + f.del, 0)
  const root = read?.root ?? ''
  const full = (p: string) => root.replace(/\/+$/, '') + '/' + p
  const sub = read?.repo ? [root, t('card.filesN', { n: files.length }) + (read.more ? '+' : '')].join(' · ') : undefined
  return { sid, pane, against, setAgainst, read, error, reload: () => setAgain((n) => n + 1), folded, setFolded, alone, put, files, foldAtFirst, loadAlone, add, del, root, full, sub }
}
export type ChangesState = ReturnType<typeof useChanges>

export function ChangesView({
  sid,
  pane,
  base,
  start,
  acts,
  review,
  onClose,
}: {
  sid: string
  pane: string
  base?: string
  start: ChangesAgainst
  acts?: ChangesActs
  review?: ChangesReviewSend
  onClose: () => void
}) {
  usePrefs() // (its colours follow the theme)
  const c = useChanges(sid, pane, base ? start : 'work')
  return (
    <Dialog title={t('gch.title')} onClose={onClose} wide hideTitle className="dlg gch-dialog">
      <DialogHead
        icon={<GitCompareArrows size={18} />}
        title={t('gch.title')}
        oneLine
        sub={c.sub}
        subText={c.root}
        tools={
          <HeadTool label={t('preview.reload')} onClick={c.reload}>
            <RotateCw size={16} />
          </HeadTool>
        }
        onClose={onClose}
      />
      <ChangesBody c={c} base={base} acts={acts} review={review} />
    </Dialog>
  )
}

interface EditingLine {
  id: string
  path: string
  kind: ReviewComment['kind']
  line: number
  code: string
  keepOriginalCode?: boolean
}

function ReviewCommentEditor({
  existing,
  code,
  draft,
  onChange,
  onSave,
  onCancel,
  onDelete,
}: {
  existing?: ReviewComment
  code: string
  draft: string
  onChange: (v: string) => void
  onSave: () => void
  onCancel: () => void
  onDelete?: () => void
}) {
  const inputRef = useRef<HTMLTextAreaElement>(null)
  useEffect(() => {
    const el = inputRef.current
    if (!el) return
    el.focus()
    el.setSelectionRange(el.value.length, el.value.length)
  }, [])
  return (
    <div className="gch-cmt-editor" onClick={(e) => e.stopPropagation()}>
      {existing?.stale && (
        <div className="gch-cmt-stale-box">
          <span className="gch-cmt-stale-tag">{t('gch.review.lineChanged')}</span>
          <code className="gch-cmt-orig-code">{existing.code}</code>
        </div>
      )}
      {!existing?.stale && code !== undefined && (
        <div className="gch-cmt-editor-head">
          <span>{t(existing ? 'gch.review.editTitle' : 'gch.review.addTitle')}</span>
        </div>
      )}
      <textarea
        ref={inputRef}
        className="textarea gch-cmt-input"
        rows={3}
        value={draft}
        placeholder={t('gch.review.placeholder')}
        onChange={(e) => onChange(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.preventDefault()
            e.stopPropagation()
            onCancel()
          } else if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
            e.preventDefault()
            e.stopPropagation()
            if (draft.trim()) onSave()
          }
        }}
      />
      <div className="gch-cmt-actions">
        {existing && onDelete && (
          <button type="button" className="btn btn-ghost gch-cmt-del" onClick={onDelete}>
            <Trash2 size={14} aria-hidden="true" />
            <span>{t('common.delete')}</span>
          </button>
        )}
        <div className="gch-cmt-actions-end">
          <button type="button" className="btn btn-ghost" onClick={onCancel}>
            {t('common.cancel')}
          </button>
          <button type="button" className="btn btn-primary" disabled={!draft.trim()} onClick={onSave}>
            {t('common.save')}
          </button>
        </div>
      </div>
    </div>
  )
}

function ReviewCommentCard({
  comment,
  showLocation,
  onEdit,
  onDelete,
}: {
  comment: ReviewComment
  showLocation?: boolean
  onEdit: () => void
  onDelete: () => void
}) {
  const loc =
    comment.kind === 'del'
      ? `${comment.path}:${comment.line} (${t('gch.review.removedLine')})`
      : `${comment.path}:${comment.line}`
  return (
    <div className={'gch-cmt-card' + (comment.stale ? ' is-stale' : '')} onClick={(e) => e.stopPropagation()}>
      {(showLocation || comment.stale) && (
        <div className="gch-cmt-card-head">
          {showLocation && <span className="gch-cmt-loc">{loc}</span>}
          {comment.stale && <span className="gch-cmt-stale-tag">{t('gch.review.lineChanged')}</span>}
        </div>
      )}
      {(comment.stale || showLocation) && <code className="gch-cmt-orig-code">{'> ' + comment.code}</code>}
      <p className="gch-cmt-text">{comment.text}</p>
      <div className="gch-cmt-card-acts">
        <button type="button" className="link-btn gch-cmt-act" onClick={onEdit}>
          <Pencil size={13} aria-hidden="true" />
          <span>{t('common.edit')}</span>
        </button>
        <button type="button" className="link-btn gch-cmt-act is-danger" onClick={onDelete}>
          <Trash2 size={13} aria-hidden="true" />
          <span>{t('common.delete')}</span>
        </button>
      </div>
    </div>
  )
}

// The view's body: its two readings to choose from, the files, their diffs,
// the untracked. (className: where it is — the dock's tab has its own.)
export function ChangesBody({
  c,
  base,
  acts,
  review,
  focusPath,
  focusNonce,
  className = '',
}: {
  c: ChangesState
  base?: string
  acts?: ChangesActs
  review?: ChangesReviewSend
  focusPath?: string
  focusNonce?: number
  className?: string
}) {
  const toast = useToast()
  const { sid, pane, against, setAgainst, read, error, folded, alone, put, files, foldAtFirst, loadAlone, add, del, full } = c
  const setFolded = c.setFolded
  const [ctxMenu, setCtxMenu] = useState<
    | { kind: 'file'; file: ChangedFile; viewedState: DiffFileViewedState; canMarkViewed: boolean; open: boolean; anchor: DOMRect; trigger: HTMLElement | null }
    | { kind: 'untracked'; path: string; anchor: DOMRect; trigger: HTMLElement | null }
    | null
  >(null)
  const shownBase = base ?? read?.base // (the dock's: known from the card's git, or from a reading against it)
  // Phone & tablet (< 1024px or coarse pointer) tap a row to reveal the Comment button rather than relying on hover.
  const compactTouch = useMedia('(pointer: coarse), (max-width: 1023px)')
  const isMobilePhone = useMedia('(max-width: 759.98px)')
  const rootRef = useRef<HTMLDivElement>(null)
  const [focusedFilePath, setFocusedFilePath] = useState<string | null>(null)
  const [activeFilePath, setActiveFilePath] = useState<string | null>(null)
  const [hintOpen, setHintOpen] = useState(false)
  const focusTimerRef = useRef<number | undefined>(undefined)
  const jumpRafRef = useRef<number | undefined>(undefined)
  const programmaticJumpRef = useRef<{ path: string; scrollTop: number | null } | null>(null)
  const lastFocusHandledRef = useRef<string>('')

  const scope = useMemo(() => ({ sid, pane, against }), [sid, pane, against])
  const scopeKey = reviewCommentScopeKey(scope)
  const viewedScopeKey = diffViewedScopeKey(sid, pane, against)
  const [viewedMap, setViewedMap] = useState<Record<string, string>>(() => diffViewedStore.load(viewedScopeKey))
  const autoUnfoldedModRef = useRef<Set<string>>(new Set())
  const lastNextUnviewedIdxRef = useRef<number>(-1)
  const [comments, setComments] = useState<ReviewComment[]>(() => reviewCommentStore.load(scope))
  const [selectedLineId, setSelectedLineId] = useState<string | null>(null)
  const [editing, setEditing] = useState<EditingLine | null>(null)
  const [draftText, setDraftText] = useState('')
  const [previewOpen, setPreviewOpen] = useState(false)
  const [previewText, setPreviewText] = useState('')
  const [previewError, setPreviewError] = useState('')
  const [inlineError, setInlineError] = useState('')
  const [sendingReview, setSendingReview] = useState(false)
  const scopeRef = useRef<ReviewCommentScope>(scope)
  scopeRef.current = scope
  const editingRef = useRef<EditingLine | null>(editing)
  editingRef.current = editing
  const draftTextRef = useRef<string>(draftText)
  draftTextRef.current = draftText
  const selectedLineIdRef = useRef<string | null>(selectedLineId)
  selectedLineIdRef.current = selectedLineId
  const previewSentSnapshotRef = useRef<{ sentScope: ReviewCommentScope; sentTexts: Map<string, string> } | null>(null)

  // Reload persisted comments & viewed state when session, pane, or work/base scope changes.
  useEffect(() => {
    setComments(reviewCommentStore.load(scope))
    setViewedMap(diffViewedStore.load(viewedScopeKey))
    autoUnfoldedModRef.current = new Set()
    lastNextUnviewedIdxRef.current = -1
    setSelectedLineId(null)
    setEditing(null)
    setDraftText('')
    setPreviewOpen(false)
    setPreviewError('')
    setInlineError('')
    if (jumpRafRef.current !== undefined) {
      cancelAnimationFrame(jumpRafRef.current)
      jumpRafRef.current = undefined
    }
    programmaticJumpRef.current = null
    setActiveFilePath(null)
    setHintOpen(false)
  }, [scope, viewedScopeKey])

  useEffect(
    () => () => {
      if (focusTimerRef.current !== undefined) window.clearTimeout(focusTimerRef.current)
      if (jumpRafRef.current !== undefined) cancelAnimationFrame(jumpRafRef.current)
    },
    [],
  )

  useEffect(() => {
    if (!isMobilePhone || !read?.repo || files.length <= 1) return
    const container = rootRef.current
    if (!container) return
    const syncActiveOnScroll = () => {
      const locked = programmaticJumpRef.current
      if (locked) {
        if (
          files.some((f) => f.path === locked.path) &&
          (locked.scrollTop === null || Math.abs(container.scrollTop - locked.scrollTop) <= 4)
        ) {
          setActiveFilePath((prev) => (prev === locked.path ? prev : locked.path))
          return
        }
        programmaticJumpRef.current = null
      }
      const jumpEl = container.querySelector<HTMLElement>('.gch-mobile-jump')
      const threshold = (jumpEl ? jumpEl.getBoundingClientRect().bottom : container.getBoundingClientRect().top) + 12
      const sections = container.querySelectorAll<HTMLElement>('[data-diff-path]')
      let current: string | null = files[0]?.path ?? null
      for (const sec of sections) {
        const path = sec.dataset.diffPath
        if (!path) continue
        if (sec.getBoundingClientRect().top <= threshold) {
          current = path
        } else {
          break
        }
      }
      if (current) setActiveFilePath((prev) => (prev === current ? prev : current))
    }
    container.addEventListener('scroll', syncActiveOnScroll, { passive: true })
    return () => container.removeEventListener('scroll', syncActiveOnScroll)
  }, [isMobilePhone, read?.repo, files])

  // Auto-expand and scroll to requested file path (exact or suffix match against repo-relative path).
  useEffect(() => {
    if (!focusPath || !files.length) return
    const token = `${focusNonce ?? 0}\0${focusPath}`
    if (lastFocusHandledRef.current === token) return
    const normFocus = focusPath.replace(/\/+$/, '')
    const hit =
      files.find((f) => f.path === normFocus) ??
      files.find((f) => normFocus.endsWith('/' + f.path) || f.path.endsWith('/' + normFocus))
    if (!hit) return
    lastFocusHandledRef.current = token
    put(setFolded, hit.path, false)
    setFocusedFilePath(hit.path)
    const raf = requestAnimationFrame(() => {
      const container = rootRef.current
      if (!container) return
      const sections = container.querySelectorAll<HTMLElement>('[data-diff-path]')
      for (const sec of sections) {
        if (sec.dataset.diffPath === hit.path) {
          sec.scrollIntoView({ block: 'nearest' })
          break
        }
      }
    })
    const timer = window.setTimeout(() => {
      setFocusedFilePath((cur) => (cur === hit.path ? null : cur))
    }, 2400)
    return () => {
      cancelAnimationFrame(raf)
      window.clearTimeout(timer)
    }
  }, [focusPath, focusNonce, files]) // eslint-disable-line react-hooks/exhaustive-deps

  // Stay synchronized across Dialog and Dock views showing the same scope.
  useEffect(() => {
    const onSync = (e: Event) => {
      const detail = (e as CustomEvent<{ key?: string }>).detail
      if (!detail?.key || detail.key === scopeKey) {
        setComments(reviewCommentStore.load(scope))
      }
    }
    window.addEventListener(REVIEW_COMMENTS_EVENT, onSync)
    return () => window.removeEventListener(REVIEW_COMMENTS_EVENT, onSync)
  }, [scope, scopeKey])

  // Reconcile comments against refreshed diffs: keep comments intact and mark changed lines stale.
  useEffect(() => {
    if (!read?.repo) return
    setComments((prev) => {
      if (!prev.length) return prev
      const next = reconcileReviewComments(prev, files, { more: read.more })
      if (next !== prev) reviewCommentStore.save(scope, next)
      return next
    })
  }, [read, files, scope])

  const commentsById = useMemo(() => {
    const m = new Map<string, ReviewComment>()
    for (const item of comments) m.set(item.id, item)
    return m
  }, [comments])

  const commentsByFile = useMemo(() => {
    const m = new Map<string, ReviewComment[]>()
    for (const item of comments) {
      const list = m.get(item.path) ?? []
      list.push(item)
      m.set(item.path, list)
    }
    return m
  }, [comments])

  const filePathSet = useMemo(() => new Set(files.map((f) => f.path)), [files])

  const viewedStates = useMemo(() => {
    const states = new Map<string, DiffFileViewedState>()
    const fingerprints = new Map<string, string>()
    let viewedCount = 0
    let modifiedCount = 0
    for (const f of files) {
      const fp = computeDiffFileFingerprint(f)
      fingerprints.set(f.path, fp)
      const saved = viewedMap[f.path]
      const st: DiffFileViewedState = !saved ? 'unviewed' : saved === fp ? 'viewed' : 'modified'
      states.set(f.path, st)
      if (st === 'viewed') viewedCount++
      else if (st === 'modified') modifiedCount++
    }
    return { states, fingerprints, viewedCount, modifiedCount }
  }, [files, viewedMap])

  // Auto-unfold files that changed after being marked viewed (only once per new fingerprint,
  // so the user can still manually collapse them again without fighting the UI).
  useEffect(() => {
    if (!read?.repo || !files.length) return
    const toUnfold: string[] = []
    for (const f of files) {
      if (viewedStates.states.get(f.path) !== 'modified') continue
      const token = `${f.path}\0${viewedStates.fingerprints.get(f.path) ?? ''}`
      if (autoUnfoldedModRef.current.has(token)) continue
      autoUnfoldedModRef.current.add(token)
      toUnfold.push(f.path)
    }
    if (toUnfold.length > 0) {
      setFolded((prev) => {
        const next = new Map(prev)
        for (const p of toUnfold) next.set(p, false)
        return next
      })
    }
  }, [read?.repo, files, viewedStates, setFolded])

  const toggleFileViewed = (f: ChangedFile, curState: DiffFileViewedState) => {
    if (curState === 'viewed') {
      const next = diffViewedStore.unmarkViewed(viewedScopeKey, f.path)
      setViewedMap(next)
      put(setFolded, f.path, false)
      return
    }
    if (!canMarkDiffFileViewed(f)) return
    const next = diffViewedStore.markViewed(viewedScopeKey, f)
    setViewedMap(next)
    put(setFolded, f.path, true)
  }

  const jumpToFile = (targetPath: string) => {
    if (!files.some((f) => f.path === targetPath)) return
    programmaticJumpRef.current = { path: targetPath, scrollTop: null }
    setActiveFilePath(targetPath)
    put(setFolded, targetPath, false)
    setFocusedFilePath(targetPath)
    if (focusTimerRef.current !== undefined) window.clearTimeout(focusTimerRef.current)
    if (jumpRafRef.current !== undefined) cancelAnimationFrame(jumpRafRef.current)
    jumpRafRef.current = requestAnimationFrame(() => {
      jumpRafRef.current = undefined
      const container = rootRef.current
      if (!container) return
      const sections = container.querySelectorAll<HTMLElement>('[data-diff-path]')
      let found = false
      for (const sec of sections) {
        if (sec.dataset.diffPath === targetPath) {
          found = true
          if (isMobilePhone) {
            const jumpEl = container.querySelector<HTMLElement>('.gch-mobile-jump')
            const offset = jumpEl ? jumpEl.offsetHeight + 8 : 8
            const cRect = container.getBoundingClientRect()
            const sRect = sec.getBoundingClientRect()
            container.scrollTo({ top: Math.max(0, container.scrollTop + (sRect.top - cRect.top) - offset), behavior: 'auto' })
          } else {
            sec.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
          }
          programmaticJumpRef.current = { path: targetPath, scrollTop: container.scrollTop }
          break
        }
      }
      if (!found && programmaticJumpRef.current?.path === targetPath) {
        programmaticJumpRef.current = null
      }
    })
    focusTimerRef.current = window.setTimeout(() => {
      setFocusedFilePath((cur) => (cur === targetPath ? null : cur))
    }, 2400)
  }

  const jumpToNextUnviewed = () => {
    if (!files.length) return
    const pendingIndices: number[] = []
    files.forEach((f, idx) => {
      const st = viewedStates.states.get(f.path) ?? 'unviewed'
      if (st === 'modified' || st === 'unviewed') pendingIndices.push(idx)
    })
    if (!pendingIndices.length) return
    const nextIdx =
      pendingIndices.find((idx) => idx > lastNextUnviewedIdxRef.current) ?? pendingIndices[0]
    lastNextUnviewedIdxRef.current = nextIdx
    jumpToFile(files[nextIdx].path)
  }
  const orphanFileComments = useMemo(
    () => (read?.repo ? sortReviewComments(comments.filter((item) => !filePathSet.has(item.path))) : []),
    [read?.repo, comments, filePathSet],
  )
  const staleCount = useMemo(() => comments.filter((item) => item.stale).length, [comments])

  const persist = (next: ReviewComment[]) => {
    setComments(next)
    reviewCommentStore.save(scope, next)
  }

  const openEditor = (target: EditingLine, existing?: ReviewComment) => {
    setSelectedLineId(null)
    setEditing(target)
    setDraftText(existing?.text ?? '')
  }

  const saveEditor = () => {
    if (!editing) return
    const next = upsertReviewComment(comments, {
      path: editing.path,
      kind: editing.kind,
      line: editing.line,
      code: editing.code,
      text: draftText,
      keepOriginalCode: editing.keepOriginalCode,
    })
    persist(next)
    setEditing(null)
    setDraftText('')
  }

  const deleteComment = (id: string) => {
    persist(removeReviewComment(comments, id))
    if (editing?.id === id) {
      setEditing(null)
      setDraftText('')
    }
    if (selectedLineId === id) setSelectedLineId(null)
  }

  const clearSentSnapshot = (sentScope: ReviewCommentScope, sentTexts: ReadonlyMap<string, string>) => {
    const remaining = reviewCommentStore.removeMatching(sentScope, sentTexts)
    if (reviewCommentScopeKey(scopeRef.current) !== reviewCommentScopeKey(sentScope)) return
    setComments(remaining)
    const curEdit = editingRef.current
    if (curEdit && sentTexts.has(curEdit.id) && sentTexts.get(curEdit.id) === draftTextRef.current.trim()) {
      setEditing(null)
      setDraftText('')
    }
    const curSel = selectedLineIdRef.current
    if (curSel && sentTexts.has(curSel) && !remaining.some((item) => item.id === curSel)) {
      setSelectedLineId(null)
    }
  }

  const formatCurrentSnapshot = () => {
    const sentScope = scope
    const sentTexts = new Map(comments.map((item) => [item.id, item.text] as const))
    const formatted = formatReviewCommentsMessage(
      comments,
      files.map((f) => f.path),
    )
    return { sentScope, sentTexts, formatted, tooLong: utf8ByteLength(formatted) > MAX_SEND_TEXT }
  }

  const openPreview = () => {
    const { sentScope, sentTexts, formatted } = formatCurrentSnapshot()
    previewSentSnapshotRef.current = { sentScope, sentTexts }
    setPreviewText(formatted)
    setPreviewError('')
    setInlineError('')
    setPreviewOpen(true)
  }

  const handleDirectSend = async () => {
    if (!review || sendingReview || review.sending) return
    const { sentScope, sentTexts, formatted, tooLong } = formatCurrentSnapshot()
    if (!formatted.trim()) return
    if (staleCount > 0 || tooLong || review.disabledReason) {
      openPreview()
      return
    }
    setSendingReview(true)
    setInlineError('')
    try {
      const outcome = await review.onSend(formatted)
      if (outcome.ok) {
        clearSentSnapshot(sentScope, sentTexts)
      } else {
        setInlineError(outcome.error || t('gch.review.sendFailed'))
      }
    } catch {
      setInlineError(t('gch.review.sendFailed'))
    } finally {
      setSendingReview(false)
    }
  }

  const handleInsertDraft = () => {
    if (!review?.onInsertDraft) return
    const { sentScope, sentTexts, formatted } = formatCurrentSnapshot()
    if (!formatted.trim()) return
    setInlineError('')
    review.onInsertDraft(formatted)
    clearSentSnapshot(sentScope, sentTexts)
  }

  const handleDeliverToPeer = async (peer: ReviewPeerTarget) => {
    if (sendingReview || review?.sending) return
    const { sentScope, sentTexts, formatted, tooLong } = formatCurrentSnapshot()
    if (!formatted.trim()) return
    if (tooLong) {
      setInlineError(t('convo.err.textTooLong'))
      return
    }
    setSendingReview(true)
    setInlineError('')
    try {
      const outcome = await peer.onDeliver(formatted)
      if (outcome.ok) {
        clearSentSnapshot(sentScope, sentTexts)
      } else {
        setInlineError(outcome.error || t('gch.review.sendFailed'))
      }
    } catch {
      setInlineError(t('gch.review.sendFailed'))
    } finally {
      setSendingReview(false)
    }
  }

  const handleNewReviewAgent = () => {
    if (!review?.onNewReviewAgent) return
    const { sentScope, sentTexts, formatted } = formatCurrentSnapshot()
    if (!formatted.trim()) return
    setInlineError('')
    review.onNewReviewAgent(formatted)
    clearSentSnapshot(sentScope, sentTexts)
  }

  const buildRouteMenuItems = (): MenuItem[] => {
    const out: MenuItem[] = [
      {
        label: t('gch.review.editBeforeSend'),
        icon: <Pencil size={14} aria-hidden="true" />,
        onSelect: openPreview,
      },
    ]
    if (review?.onInsertDraft) {
      out.push({
        label: t('gch.review.insertDraft'),
        icon: <TextCursorInput size={14} aria-hidden="true" />,
        onSelect: handleInsertDraft,
      })
    }
    const peers = review?.sameDirPeers ?? []
    peers.forEach((peer, idx) => {
      out.push({
        label: t('gch.review.sendToPeer', { title: peer.title }),
        icon: <Users size={14} aria-hidden="true" />,
        separator: idx === 0,
        onSelect: () => void handleDeliverToPeer(peer),
      })
    })
    if (review?.onNewReviewAgent) {
      out.push({
        label: t('gch.review.newReviewAgent'),
        icon: <Plus size={14} aria-hidden="true" />,
        separator: true,
        onSelect: handleNewReviewAgent,
      })
    }
    return out
  }

  const previewBytes = useMemo(() => utf8ByteLength(previewText), [previewText])
  const previewTooLong = previewBytes > MAX_SEND_TEXT

  const confirmSendReview = async () => {
    if (!review || sendingReview || !previewText.trim() || previewTooLong) return
    const snap = previewSentSnapshotRef.current
    const sentScope = snap?.sentScope ?? scope
    const sentTexts =
      snap && snap.sentTexts.size > 0
        ? new Map(snap.sentTexts)
        : new Map(comments.map((item) => [item.id, item.text] as const))
    setSendingReview(true)
    setPreviewError('')
    try {
      const outcome = await review.onSend(previewText)
      if (outcome.ok) {
        clearSentSnapshot(sentScope, sentTexts)
        setPreviewOpen(false)
      } else {
        setPreviewError(outcome.error)
      }
    } catch {
      setPreviewError(t('gch.review.sendFailed'))
    } finally {
      setSendingReview(false)
    }
  }

  const renderLineExtra = (info: HunkLineInfo, comment?: ReviewComment) => {
    const isEditing = editing?.id === info.id
    const isSelected = compactTouch && selectedLineId === info.id && !isEditing
    if (!isEditing && !isSelected && !comment) return null
    return (
      <div className="gch-cmt-slot">
        {isSelected && (
          <div className="gch-cmt-tapbar" onClick={(e) => e.stopPropagation()}>
            <button
              type="button"
              className="btn gch-cmt-tapbtn"
              onClick={() => openEditor({ ...info, keepOriginalCode: !!comment?.stale }, comment)}
            >
              <MessageSquarePlus size={14} aria-hidden="true" />
              <span>{t(comment ? 'gch.review.editComment' : 'gch.review.comment')}</span>
            </button>
            <button type="button" className="btn btn-ghost gch-cmt-tapcancel" onClick={() => setSelectedLineId(null)}>
              {t('common.cancel')}
            </button>
          </div>
        )}
        {isEditing ? (
          <ReviewCommentEditor
            existing={comment}
            code={info.code}
            draft={draftText}
            onChange={setDraftText}
            onSave={saveEditor}
            onCancel={() => {
              setEditing(null)
              setDraftText('')
            }}
            onDelete={comment ? () => deleteComment(comment.id) : undefined}
          />
        ) : comment ? (
          <ReviewCommentCard
            comment={comment}
            onEdit={() => openEditor({ ...info, keepOriginalCode: !!comment.stale }, comment)}
            onDelete={() => deleteComment(comment.id)}
          />
        ) : null}
      </div>
    )
  }

  const showMobileJump = isMobilePhone && !!read?.repo && files.length > 1
  const activeJumpIdx = showMobileJump
    ? Math.max(
        0,
        files.findIndex((f) => f.path === activeFilePath),
      )
    : 0
  const activeJumpFile = showMobileJump ? files[activeJumpIdx] ?? files[0] : null
  const activeJumpSlash = activeJumpFile ? activeJumpFile.path.lastIndexOf('/') : -1
  const activeJumpBase = activeJumpFile ? activeJumpFile.path.slice(activeJumpSlash + 1) : ''

  return (
    <div ref={rootRef} className={'gch term-vars ' + (isDark() ? 'dark' : 'light') + (showMobileJump ? ' has-mobile-jump' : '') + (className ? ' ' + className : '')}>
      <div className="gch-bar">
        {shownBase ? (
          <div className="gch-tabs" role="tablist" aria-label={t('gch.title')}>
            {(['work', 'base'] as const).map((a) => (
              <button key={a} type="button" role="tab" className="gch-tab" aria-selected={against === a} onClick={() => setAgainst(a)}>
                {a === 'work' ? t('gch.work') : t('card.vsBase', { base: shownBase })}
              </button>
            ))}
          </div>
        ) : (
          <span className="gch-what">{t('gch.work')}</span>
        )}
        <div className="gch-bar-trail">
          {read?.repo && files.length > 0 && <Counts add={add} del={del} />}
          {isMobilePhone && (
            <button
              type="button"
              className={'icon-btn gch-hint-toggle' + (hintOpen ? ' is-open' : '')}
              aria-label={t('gch.mobile.toggleHint')}
              title={t('gch.mobile.toggleHint')}
              aria-expanded={hintOpen}
              onClick={() => setHintOpen((v) => !v)}
            >
              <Info size={16} aria-hidden="true" />
            </button>
          )}
        </div>
      </div>
      {read?.repo && files.length > 0 && (files.length >= 2 || viewedStates.viewedCount > 0 || viewedStates.modifiedCount > 0) && (
        <div className="gch-viewed-bar" role="region" aria-label={t('gch.viewed.progress', { viewed: viewedStates.viewedCount, total: files.length })}>
          <div className="gch-viewed-meta">
            <span className="gch-viewed-text">
              {t('gch.viewed.progress', { viewed: viewedStates.viewedCount, total: files.length })}
            </span>
            <span className="gch-viewed-track" aria-hidden="true">
              <span
                className="gch-viewed-fill"
                style={{ width: `${Math.round((viewedStates.viewedCount / Math.max(1, files.length)) * 100)}%` }}
              />
            </span>
            {viewedStates.modifiedCount > 0 && (
              <span className="gch-viewed-mod-tag">
                {t('gch.viewed.modifiedCount', { n: viewedStates.modifiedCount })}
              </span>
            )}
          </div>
          <button
            type="button"
            className="btn gch-viewed-next-btn"
            disabled={viewedStates.viewedCount >= files.length && viewedStates.modifiedCount === 0}
            onClick={jumpToNextUnviewed}
          >
            {t('gch.viewed.nextUnviewed')}
          </button>
        </div>
      )}
      {comments.length > 0 && (
        <div className="gch-review-bar" role="region" aria-label={t('gch.review.send')}>
          <div className="gch-review-bar-row">
            <div className="gch-review-meta">
              <MessageSquare size={15} aria-hidden="true" />
              <span className="gch-review-count">{t('gch.review.pendingCount', { n: comments.length })}</span>
              {staleCount > 0 && <span className="gch-cmt-stale-tag">{t('gch.review.staleCount', { n: staleCount })}</span>}
            </div>
            {review && (
              <div className="gch-review-split">
                <button
                  type="button"
                  className="btn btn-primary gch-review-send-btn"
                  disabled={sendingReview || !!review.sending}
                  onClick={() => void handleDirectSend()}
                >
                  <Send size={13} aria-hidden="true" />
                  <span>{sendingReview ? t('gch.review.sending') : t('gch.review.sendN', { n: comments.length })}</span>
                </button>
                <Menu
                  label={t('gch.review.routeMenuAria')}
                  items={buildRouteMenuItems}
                  button={(open, toggle) => (
                    <button
                      type="button"
                      className={'btn btn-primary gch-review-more-btn' + (open ? ' is-open' : '')}
                      disabled={sendingReview || !!review.sending}
                      aria-label={t('gch.review.routeMenuAria')}
                      aria-haspopup="menu"
                      aria-expanded={open}
                      onClick={toggle}
                    >
                      <ChevronDown size={13} aria-hidden="true" />
                    </button>
                  )}
                />
              </div>
            )}
          </div>
          {inlineError && (
            <p className="gch-review-inline-err" role="alert">
              {inlineError}
            </p>
          )}
        </div>
      )}
      {(!isMobilePhone || hintOpen) && (
        <p className="gch-hint">
          {t(against === 'work' ? 'gch.workHint' : 'card.vsBaseHint')}
          {read?.repo && files.length > 0 && (getLang() === 'en' ? ' ' : '') + t(compactTouch ? 'gch.review.hintTouch' : 'gch.review.hintDesktop')}
        </p>
      )}
      {showMobileJump && activeJumpFile && (
        <div className="gch-mobile-jump" role="navigation" aria-label={t('gch.mobile.fileJumpAria')}>
          <button
            type="button"
            className="icon-btn gch-mobile-jump-nav"
            disabled={activeJumpIdx <= 0}
            aria-label={t('gch.mobile.prevFile')}
            title={t('gch.mobile.prevFile')}
            onClick={() => {
              const prev = files[activeJumpIdx - 1]
              if (prev) jumpToFile(prev.path)
            }}
          >
            <ChevronLeft size={18} aria-hidden="true" />
          </button>
          <Menu
            label={t('gch.mobile.fileJumpAria')}
            heading={t('gch.mobile.fileJumpAria')}
            items={() =>
              files.map((f) => {
                const sl = f.path.lastIndexOf('/')
                const baseName = f.path.slice(sl + 1)
                const dirName = sl >= 0 ? f.path.slice(0, sl) : ''
                const vst = viewedStates.states.get(f.path) ?? 'unviewed'
                const counts = f.binary ? t('gch.binaryTag') : `+${f.add} −${f.del}`
                return {
                  label: baseName,
                  hint: dirName ? `${dirName} · ${counts}` : counts,
                  icon: vst === 'viewed' ? <Check size={15} /> : <FileText size={15} />,
                  checked: f.path === activeJumpFile.path,
                  onSelect: () => jumpToFile(f.path),
                }
              })
            }
            button={(open, toggle) => (
              <button
                type="button"
                className="gch-mobile-jump-picker"
                aria-label={t('gch.mobile.fileJumpAria')}
                aria-haspopup="menu"
                aria-expanded={open}
                onClick={toggle}
              >
                <FileText size={14} className="gch-mobile-jump-ic" aria-hidden="true" />
                <span className="gch-mobile-jump-name">{activeJumpBase}</span>
                <span className="gch-mobile-jump-pos">
                  ({activeJumpIdx + 1}/{files.length})
                </span>
                {!activeJumpFile.binary && <Counts add={activeJumpFile.add} del={activeJumpFile.del} />}
                <ChevronDown size={14} className="gch-mobile-jump-chev" aria-hidden="true" />
              </button>
            )}
          />
          <button
            type="button"
            className="icon-btn gch-mobile-jump-nav"
            disabled={activeJumpIdx >= files.length - 1}
            aria-label={t('gch.mobile.nextFile')}
            title={t('gch.mobile.nextFile')}
            onClick={() => {
              const next = files[activeJumpIdx + 1]
              if (next) jumpToFile(next.path)
            }}
          >
            <ChevronRight size={18} aria-hidden="true" />
          </button>
        </div>
      )}
      {error ? (
        <div className="gch-note" role="alert">
          <p>{error}</p>
          <button type="button" className="btn" onClick={c.reload}>{t('common.retry')}</button>
        </div>
      ) : !read ? (
        <p className="gch-note">{t('common.loading')}</p>
      ) : !read.repo ? (
        <p className="gch-note">{reasonText(read.reason ?? '', base)}</p>
      ) : (
        <>
          {files.length === 0 && !read.untracked?.length && read.untracked_more && <p className="gch-note">{t('gch.untrackedUnread')}</p>}
          {files.length === 0 && !read.untracked?.length && !read.untracked_more && <p className="gch-note">{against === 'work' ? t('gch.none') : t('gch.noneBase', { base: read.base ?? base ?? '' })}</p>}
          {files.map((f) => {
            const st = alone.get(f.path)
            const viewedState = viewedStates.states.get(f.path) ?? 'unviewed'
            const canMarkViewed = canMarkDiffFileViewed(f)
            const open = !(folded.get(f.path) ?? (viewedState === 'viewed' ? true : foldAtFirst.get(f.path)))
            const n = lineCount(f)
            const slash = f.path.lastIndexOf('/')
            const stKey = ('gch.st.' + (STATUS.has(f.status) ? f.status : 'M')) as I18nKey
            const fileComments = commentsByFile.get(f.path) ?? []
            const renderedKeys = open && !f.binary && f.hunks?.length ? collectDiffLines(f.hunks).lines : null
            const detachedInFile =
              open && !f.binary && renderedKeys
                ? sortReviewComments(
                    fileComments.filter((item) => !renderedKeys.has(reviewCommentSideKey(item.kind, item.line))),
                  )
                : []
            return (
              <section
                key={f.path}
                className={
                  'gch-file' +
                  (focusedFilePath === f.path ? ' is-focused-file' : '') +
                  (viewedState === 'viewed' ? ' is-viewed' : viewedState === 'modified' ? ' is-modified' : '')
                }
                data-diff-path={f.path}
                data-status={f.status}
                data-viewed-state={viewedState}
              >
                <div
                  className="gch-file-head"
                  onContextMenu={(e) => {
                    if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                    e.preventDefault()
                    e.stopPropagation()
                    setCtxMenu({
                      kind: 'file',
                      file: f,
                      viewedState,
                      canMarkViewed,
                      open,
                      anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                      trigger: e.currentTarget.querySelector<HTMLElement>('.gch-file-btn') ?? e.currentTarget,
                    })
                  }}
                >
                  <button type="button" className="gch-file-btn" aria-expanded={open} onClick={() => put(setFolded, f.path, open)} title={f.from ? f.from + ' → ' + f.path : f.path}>
                    <ChevronRight size={14} className="gch-chev" aria-hidden="true" />
                    <span className={'gch-st is-' + f.status} title={t(stKey)}>{STATUS.has(f.status) ? f.status : 'M'}</span>
                    {(isMobilePhone || (className && /\bis-docked\b/.test(className))) ? (() => {
                      const rawDir = slash >= 0 ? f.path.slice(0, slash) : ''
                      const parts = rawDir.split('/').filter(Boolean)
                      const shortDirLabel = parts.length > 3 ? '…/' + parts.slice(-2).join('/') : rawDir
                      return (
                        <span className="gch-path is-name-first">
                          <span className="gch-name">{f.path.slice(slash + 1)}</span>
                          {shortDirLabel && <span className="gch-dir">{shortDirLabel}</span>}
                          {f.from && <span className="gch-from">{t('gch.renamed', { from: f.from })}</span>}
                        </span>
                      )
                    })() : (
                      <span className="gch-path">
                        {slash >= 0 && <span className="gch-dir">{f.path.slice(0, slash + 1)}</span>}
                        <span className="gch-name">{f.path.slice(slash + 1)}</span>
                        {f.from && <span className="gch-from">{t('gch.renamed', { from: f.from })}</span>}
                      </span>
                    )}
                    {fileComments.length > 0 && (
                      <span className="gch-file-cmts" title={t('gch.review.fileCount', { n: fileComments.length })}>
                        <MessageSquare size={12} aria-hidden="true" />
                        <span>{fileComments.length}</span>
                      </span>
                    )}
                    {f.binary ? <span className="gch-bin">{t('gch.binaryTag')}</span> : <Counts add={f.add} del={f.del} />}
                  </button>
                  {viewedState === 'modified' && (
                    <span className="gch-file-mod-tag" title={t('gch.viewed.modifiedTitle')}>
                      {t('gch.viewed.modifiedTag')}
                    </span>
                  )}
                  <button
                    type="button"
                    className={'gch-file-viewed-btn' + (viewedState === 'viewed' ? ' is-viewed' : '')}
                    aria-pressed={viewedState === 'viewed'}
                    disabled={!canMarkViewed && viewedState !== 'viewed'}
                    title={
                      !canMarkViewed && viewedState !== 'viewed'
                        ? t('gch.viewed.truncatedDisabled')
                        : viewedState === 'viewed'
                          ? t('gch.viewed.unmarkTitle')
                          : viewedState === 'modified'
                            ? t('gch.viewed.modifiedTitle')
                            : t('gch.viewed.markTitle')
                    }
                    onClick={() => toggleFileViewed(f, viewedState)}
                  >
                    <Check size={12} aria-hidden="true" />
                    <span>{t(viewedState === 'viewed' ? 'gch.viewed.marked' : 'gch.viewed.mark')}</span>
                  </button>
                  {acts?.view && f.status !== 'D' && (
                    <button type="button" className="icon-btn gch-file-tool" onClick={() => acts.view!(full(f.path))} aria-label={t('gch.open')} title={t('gch.open')}>
                      <Eye size={16} />
                    </button>
                  )}
                </div>
                {open &&
                  (f.binary ? (
                    <p className="gch-file-note">{t('gch.binary')}</p>
                  ) : (
                    <>
                      {!!f.hunks?.length && (
                        <Hunks
                          hunks={f.hunks}
                          className="is-whole"
                          review={{
                            path: f.path,
                            compactTouch,
                            commentsById,
                            selectedLineId,
                            editingLineId: editing?.id ?? null,
                            onSelectLine: (info) =>
                              setSelectedLineId((cur) => (cur === info.id ? null : info.id)),
                            onOpenEditor: (info) => {
                              const existing = commentsById.get(info.id)
                              openEditor({ ...info, keepOriginalCode: !!existing?.stale }, existing)
                            },
                            renderLineExtra,
                          }}
                        />
                      )}
                      {detachedInFile.length > 0 && (
                        <div className="gch-orphans-in-file">
                          {detachedInFile.map((item) =>
                            editing?.id === item.id ? (
                              <div key={item.id} className="gch-cmt-slot">
                                <ReviewCommentEditor
                                  existing={item}
                                  code={item.code}
                                  draft={draftText}
                                  onChange={setDraftText}
                                  onSave={saveEditor}
                                  onCancel={() => {
                                    setEditing(null)
                                    setDraftText('')
                                  }}
                                  onDelete={() => deleteComment(item.id)}
                                />
                              </div>
                            ) : (
                              <div key={item.id} className="gch-cmt-slot">
                                <ReviewCommentCard
                                  comment={item}
                                  showLocation
                                  onEdit={() =>
                                    openEditor(
                                      {
                                        id: item.id,
                                        path: item.path,
                                        kind: item.kind,
                                        line: item.line,
                                        code: item.code,
                                        keepOriginalCode: true,
                                      },
                                      item,
                                    )
                                  }
                                  onDelete={() => deleteComment(item.id)}
                                />
                              </div>
                            ),
                          )}
                        </div>
                      )}
                      {/* (Left out, or cut with others — lines of it or none, a change of type's second
                          half, say: said so whatever was read, and read alone on asking; asked again
                          after a failure — review, 11-15. Read alone and still cut: said, no more to ask.) */}
                      {f.omitted || f.cut ? (
                        <div className="gch-file-note">
                          <span>{typeof st === 'string' && st !== 'loading' ? st : t(f.omitted ? 'gch.omitted' : 'gch.cut')}</span>
                          {typeof st !== 'object' && (
                            <button type="button" className="btn" disabled={st === 'loading'} onClick={() => loadAlone(f)}>
                              {st === 'loading' ? t('common.loading') : t(st ? 'common.retry' : 'gch.load')}
                            </button>
                          )}
                        </div>
                      ) : (
                        !f.hunks?.length && <p className="gch-file-note">{t(f.from ? 'gch.movedOnly' : 'gch.noLines')}</p>
                      )}
                    </>
                  ))}
                {!open && n > 0 && (
                  <button type="button" className="gch-file-note gch-unfold" onClick={() => put(setFolded, f.path, false)}>
                    {t('gch.folded', { n })}
                  </button>
                )}
              </section>
            )
          })}
          {orphanFileComments.length > 0 && (
            <section className="gch-orphans">
              <h3 className="gch-head">{t('gch.review.orphanedTitle', { n: orphanFileComments.length })}</h3>
              <p className="gch-hint">{t('gch.review.orphanedHint')}</p>
              <div className="gch-orphans-list">
                {orphanFileComments.map((item) =>
                  editing?.id === item.id ? (
                    <div key={item.id} className="gch-cmt-slot">
                      <ReviewCommentEditor
                        existing={item}
                        code={item.code}
                        draft={draftText}
                        onChange={setDraftText}
                        onSave={saveEditor}
                        onCancel={() => {
                          setEditing(null)
                          setDraftText('')
                        }}
                        onDelete={() => deleteComment(item.id)}
                      />
                    </div>
                  ) : (
                    <div key={item.id} className="gch-cmt-slot">
                      <ReviewCommentCard
                        comment={item}
                        showLocation
                        onEdit={() =>
                          openEditor(
                            {
                              id: item.id,
                              path: item.path,
                              kind: item.kind,
                              line: item.line,
                              code: item.code,
                              keepOriginalCode: true,
                            },
                            item,
                          )
                        }
                        onDelete={() => deleteComment(item.id)}
                      />
                    </div>
                  ),
                )}
              </div>
            </section>
          )}
          {read.more && <p className="gch-note">{t('gch.more')}</p>}
          {(!!read.untracked?.length || (read.untracked_more && files.length > 0)) && (
            <section className="gch-untracked">
              <h3 className="gch-head">{t('gch.untracked', { n: (read.untracked?.length ?? 0) + (read.untracked_more ? '+' : '') })}</h3>
              <p className="gch-hint">{t('gch.untrackedHint')}</p>
              <ul>
                {(read.untracked ?? []).map((p) => {
                  const dir = p.endsWith('/')
                  const go = dir ? acts?.open && (() => acts.open!(full(p).replace(/\/+$/, ''))) : acts?.view && (() => acts.view!(full(p)))
                  return (
                    <li key={p}>
                      {go ? (
                        <button
                          type="button"
                          className="gch-ut"
                          onClick={go}
                          title={full(p)}
                          onContextMenu={(e) => {
                            if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                            e.preventDefault()
                            e.stopPropagation()
                            setCtxMenu({
                              kind: 'untracked',
                              path: p,
                              anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                              trigger: e.currentTarget,
                            })
                          }}
                        >
                          {dir ? <FolderOpen size={14} /> : <Eye size={14} />} <span className="gch-path">{p}</span>
                        </button>
                      ) : (
                        <span
                          className="gch-ut"
                          onContextMenu={(e) => {
                            if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                            e.preventDefault()
                            e.stopPropagation()
                            setCtxMenu({
                              kind: 'untracked',
                              path: p,
                              anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                              trigger: e.currentTarget,
                            })
                          }}
                        >
                          <span className="gch-path">{p}</span>
                        </span>
                      )}
                    </li>
                  )
                })}
              </ul>
              {read.untracked_more && <p className="gch-hint">{t('gch.untrackedMore')}</p>}
            </section>
          )}
        </>
      )}
      {ctxMenu && (
        <MenuLayer
          label={ctxMenu.kind === 'file' ? ctxMenu.file.path : ctxMenu.path}
          heading={ctxMenu.kind === 'file' ? ctxMenu.file.path : ctxMenu.path}
          anchor={ctxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => ctxMenu.trigger}
          items={(ctxMenu.kind === 'file'
            ? [
                acts?.view && ctxMenu.file.status !== 'D'
                  ? {
                      label: t('gch.open'),
                      icon: <Eye size={16} />,
                      onSelect: () => acts.view!(full(ctxMenu.file.path)),
                    }
                  : null,
                (acts?.reveal || acts?.open) && ctxMenu.file.status !== 'D'
                  ? {
                      label: t('convo.path.reveal'),
                      icon: <FolderOpen size={16} />,
                      onSelect: () => {
                        const targetFull = full(ctxMenu.file.path)
                        if (acts.reveal) acts.reveal(targetFull)
                        else acts.open!(parentDirOf(targetFull))
                      },
                    }
                  : null,
                {
                  label: t(ctxMenu.viewedState === 'viewed' ? 'gch.viewed.unmarkTitle' : 'gch.viewed.mark'),
                  icon: <Check size={16} />,
                  checked: ctxMenu.viewedState === 'viewed',
                  disabled: !ctxMenu.canMarkViewed && ctxMenu.viewedState !== 'viewed',
                  separator: Boolean(ctxMenu.file.status !== 'D' && (acts?.view || acts?.reveal || acts?.open)),
                  onSelect: () => toggleFileViewed(ctxMenu.file, ctxMenu.viewedState),
                },
                {
                  label: ctxMenu.open
                    ? t('convo.shell.collapse')
                    : getLang().startsWith('zh')
                      ? '展开差异'
                      : 'Expand diff',
                  icon: ctxMenu.open ? <ChevronDown size={16} /> : <ChevronRight size={16} />,
                  onSelect: () => put(setFolded, ctxMenu.file.path, ctxMenu.open),
                },
                {
                  label: t('convo.path.copy'),
                  icon: <Copy size={16} />,
                  separator: true,
                  onSelect: () => {
                    void copyText(ctxMenu.file.path).then((ok) => {
                      if (ok) toast(t('common.copied'))
                    })
                  },
                },
              ]
            : (() => {
                const u = ctxMenu.path
                const isDir = u.endsWith('/')
                return [
                  !isDir && acts?.view
                    ? {
                        label: t('gch.open'),
                        icon: <Eye size={16} />,
                        onSelect: () => acts.view!(full(u)),
                      }
                    : null,
                  (isDir ? acts?.open : acts?.reveal || acts?.open)
                    ? {
                        label: t('convo.path.reveal'),
                        icon: <FolderOpen size={16} />,
                        onSelect: () => {
                          if (isDir) acts!.open!(full(u).replace(/\/+$/, ''))
                          else if (acts!.reveal) acts!.reveal(full(u))
                          else acts!.open!(parentDirOf(full(u)))
                        },
                      }
                    : null,
                  {
                    label: t('convo.path.copy'),
                    icon: <Copy size={16} />,
                    separator: Boolean((!isDir && acts?.view) || (isDir ? acts?.open : acts?.reveal || acts?.open)),
                    onSelect: () => {
                      void copyText(u).then((ok) => {
                        if (ok) toast(t('common.copied'))
                      })
                    },
                  },
                ]
              })()
          ).filter(Boolean) as MenuItem[]}
          onClose={() => setCtxMenu(null)}
        />
      )}
      {previewOpen && (
        <Dialog
          title={t('gch.review.previewTitle')}
          onClose={() => {
            if (!sendingReview) setPreviewOpen(false)
          }}
          guard={sendingReview}
          busy={sendingReview}
          wide
          hideTitle
          className="dlg gch-review-dialog"
        >
          <DialogHead
            icon={<Send size={18} />}
            title={t('gch.review.previewTitle')}
            sub={t('gch.review.previewSub', { n: comments.length })}
            onClose={() => {
              if (!sendingReview) setPreviewOpen(false)
            }}
          />
          <div className="dlg-body gch-review-body">
            {review?.disabledReason && (
              <p className="gch-review-err" role="alert">
                {review.disabledReason}
              </p>
            )}
            {previewError && (
              <p className="gch-review-err" role="alert">
                {previewError}
              </p>
            )}
            {previewTooLong && (
              <p className="gch-review-err" role="alert">
                {t('convo.err.textTooLong')}
              </p>
            )}
            <textarea
              className="textarea gch-review-preview"
              rows={12}
              value={previewText}
              disabled={sendingReview}
              aria-label={t('gch.review.previewTitle')}
              onChange={(e) => setPreviewText(e.target.value)}
            />
          </div>
          <div className="dlg-foot">
            <button type="button" className="btn btn-ghost" disabled={sendingReview} onClick={() => setPreviewOpen(false)}>
              {t('common.cancel')}
            </button>
            <button
              type="button"
              className="btn btn-primary"
              disabled={sendingReview || !!review?.sending || !!review?.disabledReason || !previewText.trim() || previewTooLong}
              onClick={() => void confirmSendReview()}
            >
              {sendingReview ? t('gch.review.sending') : t('gch.review.confirmSend')}
            </button>
          </div>
        </Dialog>
      )}
    </div>
  )
}
