import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { ArrowUp, ChevronRight, Eye, EyeOff, Folder, GitBranch, House, RotateCw, TriangleAlert } from 'lucide-react'
import { api, ApiError, errorText, type FileEntry, type FileListing } from '../api'
import { Dialog } from '../components/ui'
import { t } from '../i18n'
import {
  buildBreadcrumbs,
  classifyDirError,
  extractVisibleDirs,
  joinDirPath,
  parentDirPath,
  planInitialDirPath,
  shouldFallbackToHome,
  type DirErrorKind,
} from './remoteDirPickerLogic'

export interface RemoteDirPickerDialogProps {
  sessionId: string
  initialPath: string
  onSelect: (path: string) => void
  onClose: () => void
  returnFocus?: () => HTMLElement | null
  listDir?: (path: string) => Promise<FileListing>
}

interface DirErrorState {
  kind: DirErrorKind
  message: string
  attempted: string
}

export function RemoteDirPickerDialog({
  sessionId,
  initialPath,
  onSelect,
  onClose,
  returnFocus,
  listDir,
}: RemoteDirPickerDialogProps) {
  const fetchListing = useCallback(
    (p: string) => {
      if (listDir) return listDir(p)
      return api<FileListing>('GET', `/api/sessions/${sessionId}/files?path=${encodeURIComponent(p)}`, undefined, {
        timeoutMs: 30000,
      })
    },
    [listDir, sessionId],
  )

  const [path, setPath] = useState<string | null>(null)
  const [listing, setListing] = useState<FileListing | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<DirErrorState | null>(null)
  const [showHidden, setShowHidden] = useState(false)
  const [activeIdx, setActiveIdx] = useState(0)
  const [navGen, setNavGen] = useState(0)

  const seq = useRef(0)
  const crumbsRef = useRef<HTMLElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const rowRefs = useRef<(HTMLButtonElement | null)[]>([])

  const applyListing = useCallback((l: FileListing) => {
    setListing(l)
    setPath(l.path)
    setError(null)
    setActiveIdx(0)
    setNavGen((g) => g + 1)
    listRef.current?.scrollTo?.(0, 0)
  }, [])

  const formatError = useCallback((e: unknown, attempted: string): DirErrorState => {
    const code = e instanceof ApiError ? e.code : undefined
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
        applyListing(l)
      } catch (e) {
        if (n !== seq.current) return
        const code = e instanceof ApiError ? e.code : undefined
        if (fallbackHome && targetPath !== '' && shouldFallbackToHome(code)) {
          try {
            const homeListing = await fetchListing('')
            if (n !== seq.current) return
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
  }, [sessionId])

  const { dirs, hiddenDirCount, isGitRepo } = useMemo(
    () => extractVisibleDirs(listing, showHidden),
    [listing, showHidden],
  )

  useEffect(() => {
    setActiveIdx((prev) => {
      if (dirs.length === 0) return -1
      return prev < 0 || prev >= dirs.length ? 0 : prev
    })
  }, [dirs.length])

  // After a directory navigation completes (or fails), move focus into the new
  // listing's first folder row (or the listbox container when empty/errored) so
  // unmounting the previously focused button never drops focus to document.body.
  useEffect(() => {
    if (navGen === 0) return
    if (!error && dirs.length > 0 && rowRefs.current[0]) {
      rowRefs.current[0].focus()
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
      void load(joinDirPath(path, entry.name), false)
    },
    [load, path],
  )

  const goUp = useCallback(() => {
    if (error?.attempted && error.attempted.startsWith('/') && error.attempted !== '/') {
      void load(parentDirPath(error.attempted), false)
    } else if (path && path !== '/') {
      void load(parentDirPath(path), false)
    }
  }, [error?.attempted, load, path])

  const goHome = useCallback(() => {
    void load('', false)
  }, [load])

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

    if (dirs.length === 0) return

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

    if (e.key === 'Enter' && !inTextField) {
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
                    onClick={() => void load(c.path, false)}
                    title={c.path}
                  >
                    {c.label}
                  </button>
                </span>
              )
            })}
          </nav>
        )}

        <div
          className={'dir-picker-list' + (loading ? ' is-loading' : '')}
          ref={listRef}
          role="listbox"
          aria-label={t('newAgent.dirPicker.listLabel')}
          tabIndex={0}
        >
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
            <p className="hint dir-picker-note">
              {hiddenDirCount > 0 && !showHidden ? (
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
                  onClick={() => enterDir(d)}
                >
                  <Folder size={16} className="dir-picker-row-ic" aria-hidden="true" />
                  <span className="dir-picker-row-name">
                    {d.name}
                    {d.link && (
                      <span className="dir-picker-link" aria-label={t('files.link')} title={t('files.link')}>
                        ↗
                      </span>
                    )}
                  </span>
                  <ChevronRight size={15} className="dir-picker-row-arrow" aria-hidden="true" />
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
              disabled={!path || loading || !!error}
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
    </Dialog>
  )
}
