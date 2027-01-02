import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { Check, Copy, GitBranch, GitFork, RotateCw, TriangleAlert } from 'lucide-react'
import { ApiError, errorText } from '../api'
import { Dialog, MenuLayer, copyText, useToast, type MenuItem } from '../components/ui'
import { getLang, hasKey, t, type I18nKey } from '../i18n'
import { fetchHostWorktrees } from './worktreeCache'
import {
  classifyWorktreeFailure,
  classifyWorktreeRow,
  matchRunningAgentsToWorktrees,
  pathBaseName,
  type GitWorktreesResponse,
  type RunningAgentRef,
  type WorktreeBadgeKind,
  type WorktreeErrorKind,
  type WorktreeRowView,
} from './worktreeLogic'

export interface WorktreePickerDialogProps {
  sessionId?: string
  hostId: number
  preferHostApi?: boolean
  initialDir: string
  runningAgents: readonly RunningAgentRef[]
  onSelect: (path: string) => void
  onClose: () => void
  returnFocus?: () => HTMLElement | null
  loadWorktrees?: (dir: string, opts?: { force?: boolean; signal?: AbortSignal }) => Promise<GitWorktreesResponse>
}

function trOr(key: string, zhFallback: string, enFallback: string): string {
  if (hasKey(key)) return t(key as I18nKey)
  return getLang().startsWith('zh') ? zhFallback : enFallback
}

interface PickerErrorState {
  kind: WorktreeErrorKind
  message: string
  retryable: boolean
}

function badgeLabel(kind: WorktreeBadgeKind): string {
  switch (kind) {
    case 'main':
      return t('worktree.badgeMain')
    case 'worktree':
      return t('worktree.badgeWorktree')
    case 'locked':
      return t('worktree.badgeLocked')
    case 'locked_orphan':
      return t('worktree.badgeLockedOrphan')
    case 'prunable':
      return t('worktree.badgePrunable')
    case 'bare':
      return t('worktree.badgeBare')
  }
}

function rowTitle(row: WorktreeRowView): string {
  if (row.titleKind === 'bare') return t('worktree.bare')
  if (row.titleKind === 'branch') return row.branch ?? ''
  if (row.titleKind === 'detached') {
    return row.head ? t('worktree.detachedHead', { head: row.head }) : t('worktree.detached')
  }
  return row.fallbackName ?? ''
}

function formatFailure(kind: WorktreeErrorKind, rawErr?: unknown): PickerErrorState {
  const code = rawErr instanceof ApiError ? rawErr.code : undefined
  if (code === 'interactive_auth_required' || code === 'auth_interactive_required') {
    return {
      kind: 'failed',
      message: trOr(
        'dirPicker.errInteractiveAuth',
        '此主机需要交互式认证，请先在终端连接一次后再浏览。',
        'Interactive authentication is required; connect to this host in a terminal first.',
      ),
      retryable: false,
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
      retryable: false,
    }
  }
  const keyMap: Record<Exclude<WorktreeErrorKind, 'failed'>, I18nKey> = {
    nodir: 'worktree.err.nodir',
    nogit: 'worktree.err.nogit',
    oldgit: 'worktree.err.oldgit',
    norepo: 'worktree.err.norepo',
    timeout: 'worktree.err.timeout',
    bad_folder: 'worktree.err.badFolder',
    busy: 'worktree.err.busy',
  }
  const message =
    kind === 'failed'
      ? t('worktree.err.failed', { why: rawErr ? errorText(rawErr) : t('error.internal') })
      : t(keyMap[kind])
  const retryable = kind === 'timeout' || kind === 'busy' || kind === 'failed'
  return { kind, message, retryable }
}

export function WorktreePickerDialog({
  sessionId,
  hostId,
  preferHostApi = false,
  initialDir,
  runningAgents,
  onSelect,
  onClose,
  returnFocus,
  loadWorktrees,
}: WorktreePickerDialogProps) {
  const toast = useToast()
  const [data, setData] = useState<GitWorktreesResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<PickerErrorState | null>(null)
  const [selectedPath, setSelectedPath] = useState<string>('')
  const [ctxMenu, setCtxMenu] = useState<{ row: WorktreeRowView; anchor: DOMRect; trigger: HTMLElement | null } | null>(null)
  const seq = useRef(0)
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

  const doLoad = useCallback(
    async (force = false) => {
      const n = ++seq.current
      setLoading(true)
      setError(null)
      const dir = initialDir.trim() || '~'
      try {
        const res = loadWorktrees
          ? await loadWorktrees(dir, { force })
          : await fetchHostWorktrees(preferHostApi && hostId > 0 ? undefined : sessionId, hostId, dir, { force })
        if (n !== seq.current) return
        if (!res.repo) {
          setData(null)
          setError(formatFailure(classifyWorktreeFailure(res.reason)))
          return
        }
        setData(res)
        setError(null)
      } catch (e) {
        if (n !== seq.current) return
        const code = e instanceof ApiError ? e.code : undefined
        setData(null)
        setError(formatFailure(classifyWorktreeFailure(undefined, code), e))
      } finally {
        if (n === seq.current) setLoading(false)
      }
    },
    [hostId, initialDir, loadWorktrees, sessionId],
  )

  useEffect(() => {
    void doLoad(false)
  }, [doLoad])

  const rows = useMemo<WorktreeRowView[]>(() => {
    if (!data?.repo || !Array.isArray(data.worktrees)) return []
    const matched = matchRunningAgentsToWorktrees(data.worktrees, runningAgents)
    return data.worktrees.map((entry) => classifyWorktreeRow(entry, matched.get(entry.path) ?? []))
  }, [data, runningAgents])

  useEffect(() => {
    if (!rows.length) {
      setSelectedPath('')
      return
    }
    setSelectedPath((prev) => {
      if (prev && rows.some((r) => r.selectable && r.path === prev)) return prev
      const cur = data?.current_path ? rows.find((r) => r.selectable && r.path === data.current_path) : undefined
      if (cur) return cur.path
      const first = rows.find((r) => r.selectable)
      return first ? first.path : ''
    })
  }, [rows, data?.current_path])

  rowRefs.current.length = rows.length

  const selectedRow = rows.find((r) => r.selectable && r.path === selectedPath) ?? null
  const repoTitle = useMemo(() => {
    if (!data?.repo) return ''
    if (data.main_path) return pathBaseName(data.main_path)
    const first = data.worktrees?.[0]?.path
    if (!first) return ''
    return pathBaseName(first).replace(/\.git$/, '') || pathBaseName(first)
  }, [data])

  const confirm = useCallback(
    (pathToUse: string) => {
      if (!pathToUse) return
      onSelect(pathToUse)
      onClose()
    },
    [onClose, onSelect],
  )

  const onDialogKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const selectableIdxs = rows.map((r, i) => (r.selectable ? i : -1)).filter((i) => i >= 0)
    if (!selectableIdxs.length) return
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      const curIdx = rows.findIndex((r) => r.path === selectedPath)
      const pos = selectableIdxs.indexOf(curIdx)
      const nextIdx =
        e.key === 'ArrowDown'
          ? selectableIdxs[pos < 0 ? 0 : (pos + 1) % selectableIdxs.length]
          : selectableIdxs[pos <= 0 ? selectableIdxs.length - 1 : pos - 1]
      const nextRow = rows[nextIdx]
      if (nextRow) {
        setSelectedPath(nextRow.path)
        const btn = rowRefs.current[nextIdx]
        btn?.focus?.()
        btn?.scrollIntoView?.({ block: 'nearest' })
      }
      return
    }
    if (e.key === 'Enter' && selectedRow) {
      const tgt = e.target as HTMLElement | null
      if (tgt?.tagName === 'BUTTON' && !tgt.classList.contains('wt-picker-row')) return
      e.preventDefault()
      confirm(selectedRow.path)
    }
  }

  return (
    <Dialog
      title={t('worktree.picker.title')}
      onClose={onClose}
      icon={<GitFork size={18} />}
      className="wt-picker-dialog"
      returnFocus={returnFocus}
      dialogProps={{ onKeyDown: onDialogKeyDown }}
    >
      <div className="wt-picker">
        {data?.repo && (
          <div className="wt-picker-head">
            {repoTitle && <div className="wt-picker-repo">{repoTitle}</div>}
            <div className="wt-picker-meta">{t('worktree.picker.meta', { n: rows.length })}</div>
          </div>
        )}

        <div
          className={'wt-picker-list' + (loading ? ' is-loading' : '')}
          role="listbox"
          aria-label={t('worktree.picker.listLabel')}
        >
          {loading && !data && !error ? (
            <p className="hint dir-picker-note" role="status">
              {t('common.loading')}
            </p>
          ) : error ? (
            <div className="dir-picker-error" role="alert">
              <div className="dir-picker-error-head">
                <TriangleAlert size={16} aria-hidden="true" />
                <span>{error.message}</span>
              </div>
              {error.retryable && (
                <div className="dir-picker-error-actions">
                  <button type="button" className="btn" onClick={() => void doLoad(true)}>
                    <RotateCw size={14} aria-hidden="true" />
                    <span>{t('common.retry')}</span>
                  </button>
                </div>
              )}
            </div>
          ) : rows.length === 0 ? (
            <p className="hint dir-picker-note">{t('worktree.picker.empty')}</p>
          ) : (
            rows.map((row, idx) => {
              const selected = row.selectable && row.path === selectedPath
              const badgeCls =
                row.badgeKind === 'prunable'
                  ? ' is-prunable'
                  : row.badgeKind === 'locked' || row.badgeKind === 'locked_orphan'
                    ? ' is-locked'
                    : row.badgeKind === 'main'
                      ? ' is-main'
                      : ''
              return (
                <button
                  key={row.path}
                  ref={(el) => {
                    rowRefs.current[idx] = el
                  }}
                  type="button"
                  role="option"
                  aria-selected={selected}
                  aria-disabled={!row.selectable || undefined}
                  disabled={!row.selectable}
                  className={
                    'wt-picker-row' +
                    (selected ? ' is-active' : '') +
                    (!row.selectable ? ' is-disabled' : '')
                  }
                  onContextMenu={(e) => {
                    if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                    e.preventDefault()
                    e.stopPropagation()
                    if (row.selectable) setSelectedPath(row.path)
                    setCtxMenu({
                      row,
                      anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                      trigger: e.currentTarget,
                    })
                  }}
                  onClick={() => {
                    if (suppressClickRef.current) { suppressClickRef.current = false; return }
                    if (row.selectable) setSelectedPath(row.path)
                  }}
                  onDoubleClick={() => row.selectable && confirm(row.path)}
                  onTouchStart={(e) => {
                    if (e.touches.length !== 1) {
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
                      if (row.selectable) setSelectedPath(row.path)
                      setCtxMenu({
                        row,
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
                  <GitFork size={16} className="wt-picker-row-ic" aria-hidden="true" />
                  <span className="wt-picker-row-body">
                    <span className="wt-picker-row-top">
                      <span className="wt-picker-row-title">{rowTitle(row)}</span>
                      <span className={'wt-picker-badge' + badgeCls}>{badgeLabel(row.badgeKind)}</span>
                    </span>
                    <span className="wt-picker-row-sub">
                      <span className="wt-picker-row-path" title={row.path}>
                        {row.displayPath}
                      </span>
                      {row.runningAgents.length > 0 && (
                        <span
                          className="wt-picker-row-running"
                          title={t('worktree.running', { names: row.runningAgents.join(t('convo.sep')) })}
                        >
                          {t('worktree.running', { names: row.runningAgents.join(t('convo.sep')) })}
                        </span>
                      )}
                      {row.lockReason && (
                        <span className="wt-picker-row-reason" title={row.lockReason}>
                          {t('worktree.lockReason', { reason: row.lockReason })}
                        </span>
                      )}
                    </span>
                  </span>
                </button>
              )
            })
          )}
        </div>

        {data?.repo && (data.skipped ?? 0) > 0 && (
          <p className="hint dir-picker-truncated" role="status">
            {t('worktree.picker.skipped', { n: data.skipped! })}
          </p>
        )}

        <div className="dir-picker-foot">
          {selectedRow && (
            <div className="wt-picker-selected" title={selectedRow.path}>
              {selectedRow.path}
            </div>
          )}
          <div className="dialog-actions dir-picker-actions">
            <button type="button" className="btn" onClick={onClose}>
              {t('common.cancel')}
            </button>
            <button
              type="button"
              className="btn btn-primary"
              disabled={!selectedRow || loading || !!error}
              onClick={() => selectedRow && confirm(selectedRow.path)}
            >
              {t('worktree.picker.select')}
            </button>
          </div>
        </div>
      </div>
      {ctxMenu && (
        <MenuLayer
          label={rowTitle(ctxMenu.row) || ctxMenu.row.path}
          heading={rowTitle(ctxMenu.row) || ctxMenu.row.path}
          anchor={ctxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => ctxMenu.trigger}
          items={[
            ctxMenu.row.selectable
              ? {
                  label: t('worktree.picker.select'),
                  icon: <Check size={16} />,
                  onSelect: () => confirm(ctxMenu.row.path),
                }
              : null,
            {
              label: t('convo.path.copy'),
              icon: <Copy size={16} />,
              separator: ctxMenu.row.selectable,
              onSelect: () => {
                void copyText(ctxMenu.row.path).then((ok) => {
                  if (ok) toast(t('common.copied'))
                })
              },
            },
            ctxMenu.row.branch
              ? {
                  label: trOr('worktree.copyBranch', '复制分支名', 'Copy branch'),
                  icon: <GitBranch size={16} />,
                  onSelect: () => {
                    void copyText(ctxMenu.row.branch!).then((ok) => {
                      if (ok) toast(t('common.copied'))
                    })
                  },
                }
              : null,
          ].filter(Boolean) as MenuItem[]}
          onClose={() => setCtxMenu(null)}
        />
      )}
    </Dialog>
  )
}
