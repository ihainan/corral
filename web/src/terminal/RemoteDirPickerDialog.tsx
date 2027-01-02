import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { ArrowUp, Check, ChevronRight, Copy, Eye, EyeOff, Folder, FolderOpen, FolderPlus, GitBranch, House, RotateCw, Search, TriangleAlert, X } from 'lucide-react'
import { api, ApiError, errorText, type FileEntry, type FileListing } from '../api'
import { Dialog, MenuLayer, copyText, useToast, type MenuItem } from '../components/ui'
import { getLang, hasKey, t } from '../i18n'
import {
  buildBreadcrumbs,
  classifyDirError,
  cleanDirPath,
  extractVisibleDirs,
  joinDirPath,
  parentDirPath,
  planInitialDirPath,
  shouldFallbackToHome,
  type DirErrorKind,
} from './remoteDirPickerLogic'

export interface RemoteDirPickerDialogProps {
  sessionId?: string
  hostId?: number
  /** Prefer /api/hosts/{hostId}/files* over /api/sessions/{sessionId}/files* so edited host configs are never bypassed via a stale session. */
  preferHostApi?: boolean
  initialPath: string
  onSelect: (path: string) => void
  onClose: () => void
  returnFocus?: () => HTMLElement | null
  listDir?: (path: string) => Promise<FileListing>
  mkdirDir?: (dir: string, name: string) => Promise<unknown>
}

interface DirErrorState {
  kind: DirErrorKind
  message: string
  attempted: string
}

interface InlineMkdirState {
  parentDir: string
  name: string
  busy: boolean
  error: string
  opSeq: number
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

function suggestFolderName(entries: readonly FileEntry[] | undefined, base = 'untitled-folder'): string {
  const taken = new Set<string>()
  for (const e of entries ?? []) taken.add(e.name.toLowerCase())
  if (!taken.has(base.toLowerCase())) return base
  for (let i = 2; i < 10_000; i++) {
    const candidate = `${base}-${i}`
    if (!taken.has(candidate.toLowerCase())) return candidate
  }
  return `${base}-${Date.now()}`
}

function formatMkdirErr(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.code === 'file_exists') {
      return trOr('files.mkdirExists', '同名文件或文件夹已存在', 'A file or folder with this name already exists')
    }
    if (e.code === 'permission_denied') {
      return trOr('files.mkdirDenied', '没有权限在此目录创建文件夹', 'Permission denied to create folder here')
    }
    if (e.code === 'bad_name' || e.code === 'bad_request') {
      return t('files.badName')
    }
  }
  return errorText(e)
}

export function RemoteDirPickerDialog({
  sessionId,
  hostId,
  preferHostApi = false,
  initialPath,
  onSelect,
  onClose,
  returnFocus,
  listDir,
  mkdirDir,
}: RemoteDirPickerDialogProps) {
  const fetchListing = useCallback(
    (p: string) => {
      if (listDir) return listDir(p)
      if (preferHostApi && hostId && hostId > 0) {
        return api<FileListing>('GET', `/api/hosts/${hostId}/files?path=${encodeURIComponent(p)}`, undefined, {
          timeoutMs: 30000,
        })
      }
      if (sessionId) {
        return api<FileListing>('GET', `/api/sessions/${sessionId}/files?path=${encodeURIComponent(p)}`, undefined, {
          timeoutMs: 30000,
        })
      }
      if (hostId && hostId > 0) {
        return api<FileListing>('GET', `/api/hosts/${hostId}/files?path=${encodeURIComponent(p)}`, undefined, {
          timeoutMs: 30000,
        })
      }
      return Promise.reject(new ApiError(400, 'missing_target', 'no session or host selected'))
    },
    [hostId, listDir, preferHostApi, sessionId],
  )

  const createFolder = useCallback(
    (dir: string, name: string) => {
      if (mkdirDir) return mkdirDir(dir, name)
      if (preferHostApi && hostId && hostId > 0) {
        return api('POST', `/api/hosts/${hostId}/files/mkdir`, { dir, name }, { timeoutMs: 20000 })
      }
      if (sessionId) {
        return api('POST', `/api/sessions/${sessionId}/files/mkdir`, { dir, name }, { timeoutMs: 20000 })
      }
      if (hostId && hostId > 0) {
        return api('POST', `/api/hosts/${hostId}/files/mkdir`, { dir, name }, { timeoutMs: 20000 })
      }
      return Promise.reject(new ApiError(400, 'missing_target', 'no session or host selected'))
    },
    [hostId, mkdirDir, preferHostApi, sessionId],
  )

  const toast = useToast()
  const [path, setPath] = useState<string | null>(null)
  const [listing, setListing] = useState<FileListing | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<DirErrorState | null>(null)
  const [showHidden, setShowHidden] = useState(false)
  const [filterText, setFilterText] = useState('')
  const [activeIdx, setActiveIdx] = useState(0)
  const [navGen, setNavGen] = useState(0)
  const [mkdirDraft, setMkdirDraft] = useState<InlineMkdirState | null>(null)
  const [ctxMenu, setCtxMenu] = useState<
    | { kind: 'row'; entry: FileEntry; anchor: DOMRect; trigger: HTMLElement | null }
    | { kind: 'bg'; anchor: DOMRect; trigger: HTMLElement | null }
    | null
  >(null)

  const seq = useRef(0)
  const mkdirSeq = useRef(0)
  const homePathRef = useRef<string | null>(null)
  const highlightChildRef = useRef<string | null>(null)
  const crumbsRef = useRef<HTMLElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const mkdirInputRef = useRef<HTMLInputElement>(null)
  const rowRefs = useRef<(HTMLButtonElement | null)[]>([])
  const longPressRef = useRef<{ timer: number; x: number; y: number } | null>(null)
  const suppressClickRef = useRef(false)

  const clearLongPress = useCallback(() => {
    if (longPressRef.current) {
      window.clearTimeout(longPressRef.current.timer)
      longPressRef.current = null
    }
  }, [])

  useEffect(() => () => clearLongPress(), [clearLongPress])

  const applyListing = useCallback(
    (l: FileListing) => {
      const targetChild = highlightChildRef.current
      highlightChildRef.current = null
      setListing(l)
      setPath(l.path)
      setError(null)
      setFilterText('')
      setMkdirDraft(null)
      setCtxMenu(null)
      if (targetChild) {
        const { dirs: nextDirs } = extractVisibleDirs(l, showHidden)
        const hit = nextDirs.findIndex((d) => d.name === targetChild)
        setActiveIdx(hit >= 0 ? hit : 0)
      } else {
        setActiveIdx(0)
      }
      setNavGen((g) => g + 1)
      listRef.current?.scrollTo?.(0, 0)
    },
    [showHidden],
  )

  const formatError = useCallback((e: unknown, attempted: string): DirErrorState => {
    const code = e instanceof ApiError ? e.code : undefined
    if (code === 'interactive_auth_required' || code === 'auth_interactive_required') {
      return {
        kind: 'failed',
        message: trOr(
          'dirPicker.errInteractiveAuth',
          '此主机需要交互式认证，请先在终端连接一次后再浏览。',
          'Interactive authentication is required; connect to this host in a terminal first.',
        ),
        attempted,
      }
    }
    if (code === 'host_key_untrusted' || code === 'host_key_unverified') {
      return {
        kind: 'failed',
        message: trOr(
          'dirPicker.errHostKeyUntrusted',
          '此主机指纹尚未信任，请先在终端连接一次确认指纹。',
          'Host key is not trusted yet; connect once in a terminal to verify its fingerprint.',
        ),
        attempted,
      }
    }
    const kind = classifyDirError(code)
    let message: string
    if (kind === 'permission') {
      message = t('newAgent.dirPicker.errPermission')
    } else if (kind === 'not_found') {
      message = t('newAgent.dirPicker.errNotFound')
    } else {
      message = t('newAgent.dirPicker.errFailed', { why: errorText(e) })
    }
    return { kind, message, attempted }
  }, [])

  const load = useCallback(
    async (targetPath: string, fallbackHome = false) => {
      const n = ++seq.current
      setLoading(true)
      setError(null)
      try {
        const l = await fetchListing(targetPath)
        if (n !== seq.current) return
        if (targetPath === '') homePathRef.current = l.path
        applyListing(l)
      } catch (e) {
        if (n !== seq.current) return
        const code = e instanceof ApiError ? e.code : undefined
        if (fallbackHome && targetPath !== '' && shouldFallbackToHome(code)) {
          try {
            const homeListing = await fetchListing('')
            if (n !== seq.current) return
            homePathRef.current = homeListing.path
            applyListing(homeListing)
            return
          } catch (homeErr) {
            if (n !== seq.current) return
            setError(formatError(homeErr, ''))
            setNavGen((g) => g + 1)
            return
          }
        }
        setError(formatError(e, targetPath))
        setNavGen((g) => g + 1)
      } finally {
        if (n === seq.current) setLoading(false)
      }
    },
    [applyListing, fetchListing, formatError],
  )

  // Initial load from the textbox value (expanding ~ or falling back to home if missing).
  useEffect(() => {
    const plan = planInitialDirPath(initialPath)
    if (plan.mode === 'home') {
      void load('', false)
      return
    }
    if (plan.mode === 'abs') {
      void load(plan.path, true)
      return
    }
    // plan.mode === 'tilde': fetch home first, then try resolved path, falling back to home listing.
    const n = ++seq.current
    setLoading(true)
    setError(null)
    void (async () => {
      try {
        const homeListing = await fetchListing('')
        if (n !== seq.current) return
        homePathRef.current = homeListing.path
        const resolved = joinDirPath(homeListing.path, plan.sub)
        try {
          const targetListing = await fetchListing(resolved)
          if (n !== seq.current) return
          applyListing(targetListing)
        } catch (subErr) {
          if (n !== seq.current) return
          const code = subErr instanceof ApiError ? subErr.code : undefined
          if (shouldFallbackToHome(code)) {
            applyListing(homeListing)
          } else {
            setPath(homeListing.path)
            setListing(homeListing)
            setError(formatError(subErr, resolved))
            setNavGen((g) => g + 1)
          }
        }
      } catch (homeErr) {
        if (n !== seq.current) return
        setError(formatError(homeErr, ''))
        setNavGen((g) => g + 1)
      } finally {
        if (n === seq.current) setLoading(false)
      }
    })()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId, hostId])

  const { dirs: allVisibleDirs, hiddenDirCount, isGitRepo } = useMemo(
    () => extractVisibleDirs(listing, showHidden),
    [listing, showHidden],
  )

  const trimmedQuery = filterText.trim()
  const isPathQuery = trimmedQuery.startsWith('/') || trimmedQuery.startsWith('~') || trimmedQuery.startsWith('..')

  const dirs = useMemo(() => {
    if (!trimmedQuery || isPathQuery) return allVisibleDirs
    const needle = trimmedQuery.toLowerCase()
    return allVisibleDirs.filter((d) => d.name.toLowerCase().includes(needle))
  }, [allVisibleDirs, trimmedQuery, isPathQuery])

  useEffect(() => {
    setActiveIdx((prev) => {
      if (dirs.length === 0) return -1
      return prev < 0 || prev >= dirs.length ? 0 : prev
    })
  }, [dirs.length])

  // Focus inline mkdir input when opened.
  useEffect(() => {
    if (!mkdirDraft) return
    const el = mkdirInputRef.current
    if (!el) return
    el.focus?.()
    el.select?.()
  }, [mkdirDraft?.opSeq])

  // After a directory navigation completes (or fails), move focus into the active
  // folder row (or the listbox container when empty/errored) so unmounting the
  // previously focused button never drops focus to document.body.
  useEffect(() => {
    if (navGen === 0) return
    const idx = activeIdx >= 0 && activeIdx < dirs.length ? activeIdx : 0
    if (!error && dirs.length > 0 && rowRefs.current[idx]) {
      rowRefs.current[idx]!.focus()
      return
    }
    listRef.current?.focus?.()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [navGen])

  rowRefs.current.length = dirs.length

  useEffect(() => {
    const el = crumbsRef.current
    if (el) el.scrollLeft = el.scrollWidth
  }, [path])

  const crumbs = useMemo(() => buildBreadcrumbs(path), [path])
  const canGoUp = path !== null && path !== '/'

  const enterDir = useCallback(
    (entry: FileEntry) => {
      if (!path) return
      highlightChildRef.current = null
      void load(joinDirPath(path, entry.name), false)
    },
    [load, path],
  )

  const goUp = useCallback(() => {
    if (error?.attempted && error.attempted.startsWith('/') && error.attempted !== '/') {
      highlightChildRef.current = null
      void load(parentDirPath(error.attempted), false)
    } else if (path && path !== '/') {
      const cleaned = cleanDirPath(path)
      const exited = cleaned.slice(cleaned.lastIndexOf('/') + 1)
      highlightChildRef.current = exited || null
      void load(parentDirPath(cleaned), false)
    }
  }, [error?.attempted, load, path])

  const goHome = useCallback(() => {
    highlightChildRef.current = null
    void load('', false)
  }, [load])

  const jumpToPath = useCallback(async () => {
    const raw = trimmedQuery
    if (!raw || loading) return
    highlightChildRef.current = null
    if (raw === '~' || raw === '~/') {
      void load('', false)
      return
    }
    if (raw.startsWith('~/')) {
      const sub = raw.slice(2).replace(/^\/+/, '').replace(/\/+$/, '')
      if (!sub) {
        void load('', false)
        return
      }
      if (homePathRef.current) {
        void load(joinDirPath(homePathRef.current, sub), false)
        return
      }
      const n = ++seq.current
      setLoading(true)
      setError(null)
      try {
        const homeListing = await fetchListing('')
        if (n !== seq.current) return
        homePathRef.current = homeListing.path
        const target = joinDirPath(homeListing.path, sub)
        const targetListing = await fetchListing(target)
        if (n !== seq.current) return
        applyListing(targetListing)
      } catch (e) {
        if (n !== seq.current) return
        setError(formatError(e, raw))
        setNavGen((g) => g + 1)
      } finally {
        if (n === seq.current) setLoading(false)
      }
      return
    }
    if (raw.startsWith('/')) {
      void load(cleanDirPath(raw), false)
      return
    }
    if (raw.startsWith('..')) {
      const base = path || '/'
      void load(cleanDirPath(joinDirPath(base, raw)), false)
    }
  }, [trimmedQuery, loading, load, fetchListing, applyListing, formatError, path])

  const startMkdir = useCallback(() => {
    if (!path || loading || error) return
    const suggested = suggestFolderName(listing?.entries)
    const opSeq = ++mkdirSeq.current
    setMkdirDraft({ parentDir: path, name: suggested, busy: false, error: '', opSeq })
    listRef.current?.scrollTo?.(0, 0)
  }, [error, listing?.entries, loading, path])

  const submitMkdir = useCallback(async () => {
    const cur = mkdirDraft
    if (!cur || cur.busy) return
    const name = cur.name
    if (!name.trim() || name === '.' || name === '..' || name.includes('/')) {
      setMkdirDraft((d) => (d && d.opSeq === cur.opSeq ? { ...d, error: t('files.badName') } : d))
      return
    }
    const { parentDir, opSeq } = cur
    const navSeqAtStart = seq.current
    setMkdirDraft((d) => (d && d.opSeq === opSeq ? { ...d, busy: true, error: '' } : d))
    try {
      await createFolder(parentDir, name)
      if (seq.current !== navSeqAtStart || mkdirSeq.current !== opSeq) return
      const createdPath = joinDirPath(parentDir, name)
      setMkdirDraft((d) => (d && d.opSeq === opSeq ? null : d))
      highlightChildRef.current = null
      await load(createdPath, false)
    } catch (e) {
      if (seq.current !== navSeqAtStart || mkdirSeq.current !== opSeq) return
      setMkdirDraft((d) => (d && d.opSeq === opSeq ? { ...d, busy: false, error: formatMkdirErr(e) } : d))
    }
  }, [createFolder, load, mkdirDraft])

  const onDialogKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const tgt = e.target as HTMLElement | null
    const inTextField =
      !!tgt && (tgt.tagName === 'INPUT' || tgt.tagName === 'TEXTAREA' || tgt.isContentEditable)

    if (e.key === 'Backspace' && !inTextField) {
      if (canGoUp || (error?.attempted && error.attempted.startsWith('/') && error.attempted !== '/')) {
        e.preventDefault()
        goUp()
      }
      return
    }

    if (inTextField || dirs.length === 0) return

    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      const next =
        e.key === 'ArrowDown'
          ? activeIdx < 0
            ? 0
            : (activeIdx + 1) % dirs.length
          : activeIdx <= 0
            ? dirs.length - 1
            : activeIdx - 1
      setActiveIdx(next)
      const btn = rowRefs.current[next]
      btn?.focus?.()
      btn?.scrollIntoView?.({ block: 'nearest' })
      return
    }

    if (e.key === 'Enter') {
      // Let explicit buttons outside the folder list (toolbar, breadcrumbs, footer) handle their own Enter.
      if (tgt?.tagName === 'BUTTON' && !tgt.classList.contains('dir-picker-row')) return
      if (tgt?.classList.contains('dir-picker-row')) return // native click on focused folder row enters it
      const chosen = dirs[activeIdx]
      if (chosen) {
        e.preventDefault()
        enterDir(chosen)
      }
    }
  }

  return (
    <Dialog
      title={t('newAgent.dirPicker.title')}
      onClose={onClose}
      icon={<Folder size={18} />}
      className="dir-picker-dialog"
      returnFocus={returnFocus}
      dialogProps={{ onKeyDown: onDialogKeyDown }}
    >
      <div className="dir-picker">
        <div className="dir-picker-toolbar">
          <div className="dir-picker-nav">
            <button
              type="button"
              className="btn dir-picker-tool"
              onClick={goUp}
              disabled={!canGoUp || loading}
              aria-label={t('newAgent.dirPicker.up')}
              title={t('newAgent.dirPicker.up')}
            >
              <ArrowUp size={15} aria-hidden="true" />
              <span>{t('newAgent.dirPicker.up')}</span>
            </button>
            <button
              type="button"
              className="btn dir-picker-tool"
              onClick={goHome}
              disabled={loading}
              aria-label={t('newAgent.dirPicker.home')}
              title={t('newAgent.dirPicker.home')}
            >
              <House size={15} aria-hidden="true" />
              <span>{t('newAgent.dirPicker.home')}</span>
            </button>
            <button
              type="button"
              className="btn dir-picker-tool dir-picker-mkdir-btn"
              onClick={startMkdir}
              disabled={!path || loading || !!error}
              aria-label={t('files.newFolder')}
              title={t('files.newFolder')}
            >
              <FolderPlus size={15} aria-hidden="true" />
              <span>{t('files.newFolder')}</span>
            </button>
          </div>
          <div className="dir-picker-meta">
            {isGitRepo && !error && (
              <span className="dir-picker-git" title={t('newAgent.dirPicker.gitRepoHint')}>
                <GitBranch size={12} aria-hidden="true" />
                <span>{t('newAgent.dirPicker.gitRepo')}</span>
              </span>
            )}
            <button
              type="button"
              className={'btn dir-picker-tool' + (showHidden ? ' is-on' : '')}
              aria-pressed={showHidden}
              onClick={() => setShowHidden((v) => !v)}
            >
              {showHidden ? <Eye size={15} aria-hidden="true" /> : <EyeOff size={15} aria-hidden="true" />}
              <span>{t('newAgent.dirPicker.showHidden')}</span>
            </button>
          </div>
        </div>

        {crumbs.length > 0 && (
          <nav className="dir-picker-crumbs" ref={crumbsRef} aria-label={t('newAgent.dirPicker.breadcrumbs')}>
            {crumbs.map((c, idx) => {
              const isLast = idx === crumbs.length - 1
              return (
                <span key={c.path} className="crumb-wrap">
                  {idx > 1 && <span className="crumb-sep" aria-hidden="true">/</span>}
                  <button
                    type="button"
                    className="crumb dir-picker-crumb"
                    aria-current={isLast ? 'location' : undefined}
                    disabled={isLast && !error}
                    onClick={() => {
                      highlightChildRef.current = null
                      void load(c.path, false)
                    }}
                    title={c.path}
                  >
                    {c.label}
                  </button>
                </span>
              )
            })}
          </nav>
        )}

        <div className="dir-picker-search-row">
          <label className="dir-picker-search-box">
            <Search size={13} aria-hidden="true" />
            <input
              type="search"
              className="dir-picker-search-input"
              value={filterText}
              spellCheck={false}
              autoCapitalize="off"
              autoCorrect="off"
              placeholder={trOr(
                'newAgent.dirPicker.filterOrPath',
                '筛选当前目录，或输入 ~/ / /路径 按回车跳转',
                'Filter folders, or enter ~/ or /path and press Enter',
              )}
              aria-label={trOr(
                'newAgent.dirPicker.filterOrPath',
                '筛选当前目录，或输入 ~/ / /路径 按回车跳转',
                'Filter folders, or enter ~/ or /path and press Enter',
              )}
              onChange={(e) => setFilterText(e.target.value)}
              onKeyDown={(e) => {
                if (e.nativeEvent?.isComposing) return
                if (e.key === 'Enter' && isPathQuery) {
                  e.preventDefault()
                  void jumpToPath()
                } else if (e.key === 'Backspace' && filterText === '' && canGoUp) {
                  e.preventDefault()
                  goUp()
                }
              }}
            />
            {filterText && (
              <button
                type="button"
                className="dir-picker-search-clear"
                aria-label={t('common.clearSearch')}
                onClick={() => setFilterText('')}
              >
                <X size={12} aria-hidden="true" />
              </button>
            )}
          </label>
          {isPathQuery && (
            <button
              type="button"
              className="btn btn-primary dir-picker-go-btn"
              disabled={loading}
              onClick={() => void jumpToPath()}
            >
              {t('files.go')}
            </button>
          )}
        </div>

        <div
          className={'dir-picker-list' + (loading ? ' is-loading' : '')}
          ref={listRef}
          role="listbox"
          aria-label={t('newAgent.dirPicker.listLabel')}
          tabIndex={0}
          onContextMenu={(e) => {
            if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
            if (!path || loading || error) return
            const target = e.target as HTMLElement | null
            if (target?.closest('.dir-picker-row, input, textarea, [contenteditable="true"]')) return
            e.preventDefault()
            setCtxMenu({
              kind: 'bg',
              anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
              trigger: listRef.current,
            })
          }}
        >
          {mkdirDraft && !error && (
            <div className={'dir-picker-mkdir-row' + (mkdirDraft.error ? ' has-error' : '')}>
              <div className="dir-picker-mkdir-main">
                <FolderPlus size={15} className="dir-picker-row-ic" aria-hidden="true" />
                <input
                  ref={mkdirInputRef}
                  type="text"
                  className="dir-picker-mkdir-input"
                  value={mkdirDraft.name}
                  disabled={mkdirDraft.busy}
                  spellCheck={false}
                  autoCapitalize="off"
                  autoCorrect="off"
                  aria-label={t('files.newFolder')}
                  aria-invalid={Boolean(mkdirDraft.error) || undefined}
                  onChange={(e) =>
                    setMkdirDraft((d) => (d && d.opSeq === mkdirDraft.opSeq ? { ...d, name: e.target.value, error: '' } : d))
                  }
                  onKeyDown={(e) => {
                    e.stopPropagation()
                    if (e.nativeEvent?.isComposing) return
                    if (e.key === 'Enter') {
                      e.preventDefault()
                      void submitMkdir()
                    } else if (e.key === 'Escape') {
                      e.preventDefault()
                      setMkdirDraft(null)
                      listRef.current?.focus?.()
                    }
                  }}
                />
                <button
                  type="button"
                  className="icon-btn dir-picker-mkdir-act"
                  disabled={mkdirDraft.busy || !mkdirDraft.name.trim()}
                  aria-label={t('files.create')}
                  title={t('files.create')}
                  onClick={() => void submitMkdir()}
                >
                  <Check size={14} aria-hidden="true" />
                </button>
                <button
                  type="button"
                  className="icon-btn dir-picker-mkdir-act"
                  disabled={mkdirDraft.busy}
                  aria-label={t('common.cancel')}
                  title={t('common.cancel')}
                  onClick={() => {
                    setMkdirDraft(null)
                    listRef.current?.focus?.()
                  }}
                >
                  <X size={14} aria-hidden="true" />
                </button>
              </div>
              {mkdirDraft.error && (
                <div className="dir-picker-mkdir-err" role="alert">
                  {mkdirDraft.error}
                </div>
              )}
            </div>
          )}

          {error ? (
            <div className="dir-picker-error" role="alert">
              <div className="dir-picker-error-head">
                <TriangleAlert size={16} aria-hidden="true" />
                <span>{error.message}</span>
              </div>
              <div className="dir-picker-error-actions">
                <button
                  type="button"
                  className="btn"
                  onClick={() => void load(error.attempted, false)}
                >
                  <RotateCw size={14} aria-hidden="true" />
                  <span>{t('common.retry')}</span>
                </button>
                {error.attempted && error.attempted.startsWith('/') && error.attempted !== '/' && (
                  <button type="button" className="btn" onClick={goUp}>
                    <ArrowUp size={14} aria-hidden="true" />
                    <span>{t('newAgent.dirPicker.up')}</span>
                  </button>
                )}
                <button type="button" className="btn" onClick={goHome}>
                  <House size={14} aria-hidden="true" />
                  <span>{t('newAgent.dirPicker.home')}</span>
                </button>
              </div>
            </div>
          ) : listing === null ? (
            <p className="hint dir-picker-note" role="status">
              {t('common.loading')}
            </p>
          ) : dirs.length === 0 ? (
            !mkdirDraft && (
              <p className="hint dir-picker-note">
                {trimmedQuery && !isPathQuery ? (
                  <>
                    {t('files.noMatch')}{' '}
                    <button type="button" className="link-btn" onClick={() => setFilterText('')}>
                      {t('common.clearSearch')}
                    </button>
                  </>
                ) : hiddenDirCount > 0 && !showHidden ? (
                  <>
                    {hiddenDirCount === 1 ? t('newAgent.dirPicker.onlyHiddenOne') : t('newAgent.dirPicker.onlyHidden', { n: hiddenDirCount })}{' '}
                    <button
                      type="button"
                      className="link-btn"
                      onClick={() => {
                        setShowHidden(true)
                        setNavGen((g) => g + 1)
                      }}
                    >
                      {t('newAgent.dirPicker.showHidden')}
                    </button>
                  </>
                ) : (
                  t('newAgent.dirPicker.empty')
                )}
              </p>
            )
          ) : (
            dirs.map((d, idx) => {
              const active = idx === activeIdx
              return (
                <button
                  key={d.name}
                  ref={(el) => {
                    rowRefs.current[idx] = el
                  }}
                  type="button"
                  role="option"
                  aria-selected={active}
                  className={'dir-picker-row' + (active ? ' is-active' : '')}
                  onMouseEnter={() => setActiveIdx(idx)}
                  onFocus={() => setActiveIdx(idx)}
                  onClick={() => {
                    if (suppressClickRef.current) { suppressClickRef.current = false; return }
                    enterDir(d)
                  }}
                  onContextMenu={(e) => {
                    if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                    if (!path || loading || error) return
                    e.preventDefault()
                    e.stopPropagation()
                    setActiveIdx(idx)
                    setCtxMenu({
                      kind: 'row',
                      entry: d,
                      anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                      trigger: e.currentTarget,
                    })
                  }}
                  onTouchStart={(e) => {
                    if (e.touches.length !== 1 || !path || loading || error) {
                      clearLongPress()
                      return
                    }
                    const touch = e.touches[0]
                    const targetEl = e.currentTarget
                    const x = touch.clientX
                    const y = touch.clientY
                    clearLongPress()
                    suppressClickRef.current = false
                    const timer = window.setTimeout(() => {
                      longPressRef.current = null
                      suppressClickRef.current = true
                      setActiveIdx(idx)
                      setCtxMenu({
                        kind: 'row',
                        entry: d,
                        anchor: new DOMRect(x, y, 0, 0),
                        trigger: targetEl,
                      })
                    }, 500)
                    longPressRef.current = { timer, x, y }
                  }}
                  onTouchMove={(e) => {
                    const lp = longPressRef.current
                    if (!lp || e.touches.length !== 1) {
                      clearLongPress()
                      return
                    }
                    const touch = e.touches[0]
                    if (Math.hypot(touch.clientX - lp.x, touch.clientY - lp.y) > 8) {
                      clearLongPress()
                    }
                  }}
                  onTouchEnd={clearLongPress}
                  onTouchCancel={clearLongPress}
                >
                  <Folder size={15} className="dir-picker-row-ic" aria-hidden="true" />
                  <span className="dir-picker-row-name">
                    {d.name}
                    {d.link && (
                      <span className="dir-picker-link" aria-label={t('files.link')} title={t('files.link')}>
                        ↗
                      </span>
                    )}
                  </span>
                  <ChevronRight size={14} className="dir-picker-row-arrow" aria-hidden="true" />
                </button>
              )
            })
          )}
        </div>

        {listing?.truncated && !error && (
          <p className="hint dir-picker-truncated" role="status">
            {t('newAgent.dirPicker.truncated', { n: listing.entries.length })}
          </p>
        )}

        <div className="dir-picker-foot">
          <span className="dir-picker-current" title={path ?? ''}>
            {path ?? t('common.loading')}
          </span>
          <div className="dialog-actions dir-picker-actions">
            <button type="button" className="btn" onClick={onClose}>
              {t('common.cancel')}
            </button>
            <button
              type="button"
              className="btn btn-primary"
              disabled={!path || loading || !!error || Boolean(mkdirDraft?.busy)}
              onClick={() => {
                if (!path) return
                onSelect(path)
                onClose()
              }}
            >
              {t('newAgent.dirPicker.select')}
            </button>
          </div>
        </div>
      </div>
      {ctxMenu && path && (
        <MenuLayer
          label={ctxMenu.kind === 'row' ? ctxMenu.entry.name : path}
          heading={ctxMenu.kind === 'row' ? ctxMenu.entry.name : path}
          anchor={ctxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => ctxMenu.trigger}
          items={(ctxMenu.kind === 'row'
            ? [
                {
                  label: t('files.open'),
                  icon: <FolderOpen size={16} />,
                  onSelect: () => enterDir(ctxMenu.entry),
                },
                {
                  label: t('newAgent.dirPicker.select'),
                  icon: <Check size={16} />,
                  onSelect: () => {
                    onSelect(joinDirPath(path || '/', ctxMenu.entry.name))
                    onClose()
                  },
                },
                {
                  label: t('files.newFolder'),
                  icon: <FolderPlus size={16} />,
                  separator: true,
                  onSelect: startMkdir,
                },
                {
                  label: t('convo.path.copy'),
                  icon: <Copy size={16} />,
                  onSelect: () => {
                    void copyText(joinDirPath(path || '/', ctxMenu.entry.name)).then((ok) => {
                      if (ok) toast(t('common.copied'))
                    })
                  },
                },
              ]
            : [
                {
                  label: t('files.newFolder'),
                  icon: <FolderPlus size={16} />,
                  onSelect: startMkdir,
                },
                {
                  label: t('files.refresh'),
                  icon: <RotateCw size={16} />,
                  onSelect: () => void load(path, false),
                },
                {
                  label: t('newAgent.dirPicker.showHidden'),
                  icon: showHidden ? <Check size={16} /> : <span className="menu-icon-space" />,
                  checked: showHidden,
                  separator: true,
                  onSelect: () => setShowHidden((v) => !v),
                },
                {
                  label: t('convo.path.copy'),
                  icon: <Copy size={16} />,
                  separator: true,
                  onSelect: () => {
                    void copyText(path).then((ok) => {
                      if (ok) toast(t('common.copied'))
                    })
                  },
                },
              ]) as MenuItem[]}
          onClose={() => setCtxMenu(null)}
        />
      )}
    </Dialog>
  )
}
