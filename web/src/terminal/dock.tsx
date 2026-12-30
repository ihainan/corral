// The right-hand session context dock: collapsed by default, expanding on
// demand with 3 core workbench tabs (Changes 3-scope diff [turn|work|base],
// Files with directory pinning, and Side-by-Side Terminal) plus Info overview.
import { useEffect, useId, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type ReactNode } from 'react'
import { ChevronDown, ChevronRight, Copy, Eye, FolderOpen, GitCompareArrows, Info, Maximize2, Minimize2, RotateCw, SquareTerminal, X } from 'lucide-react'
import { api } from '../api'
import { getLang, t } from '../i18n'
import { isDark, refreshChromeColor, usePrefs } from '../prefs'
import { MenuLayer, copyText, useToast, type MenuItem } from '../components/ui'
import { LazyDialogSlot, lazyRetry } from '../components/lazyDialog'
import { ChangesBody, useChanges, type ChangesActs, type ChangesAgainst, type ChangesReviewSend } from './changesView'
import type { ConvoHunk } from './conversation'
import { DockImagePreview } from './DockImagePreview'
import { FilesBrowser, type GitFileStatus } from './FilesDialog'
import { isRasterImagePath, isSvgPath } from './filePreviewMeta'
import { Hunks } from './hunks'
import { PanelWindow } from './PanelWindow'
import { isLogPic } from './pictureMeta'
import { TextPreview } from './textPreview'
import { CardBody, type CardActs, type CardData } from './sessionCard'
import type { LineSpan } from './paths'
import { DOCK_TABS, DOCK_W, dockKept, keepDock, normalizeDockTab, shouldConfirmDockClose, type DockTab } from './dockState'
import {
  normalizeDiffScope,
  resolveInitialDiffScope,
  type ThreeScopeAgainst,
  type TurnDiffBundle,
  type TurnDiffToolEdit,
} from './threeScopeDiffPolicy'

const LazyPictureDialog = lazyRetry(() => import('./picture').then((m) => ({ default: m.PictureDialog })))

export { DOCK_W, dockKept, keepDock, shouldConfirmDockClose, type DockTab, type ThreeScopeAgainst }

const TAB_WORD = {
  changes: 'dock.changes',
  files: 'dock.files',
  terminal: 'dock.terminal',
  info: 'dock.info',
} as const

// What the page asks of the Files tab (AgentsChat's file acts, where there is
// a dock): a text/image file looked at (at its lines or image group), a folder
// opened, a file shown in its folder. n: each its own, taken once.
export type FilesAsk = { kind: 'file' | 'open' | 'reveal'; path: string; lines?: LineSpan; group?: string[]; n: number }
export type DockSink = {
  file: (path: string, lines?: LineSpan, opts?: { group?: string[] }) => void
  files: (path: string, dir: boolean) => void
}

export interface DockTerminalSpec {
  can: boolean
  agent?: string
  who?: string
  letters?: boolean
  press: () => Record<string, unknown>
  onSettled: () => void
  onInput?: () => void
  onFull?: () => void
}

// Per conversation, while the page is: which of the 3 Changes scopes it showed;
// and the tap last taken (each taken once: a later remount shows what was chosen since).
const scopeKept = new Map<string, ThreeScopeAgainst>()
const tapTaken = new Map<string, number>()
// The Files tab's, per conversation: the folder it was in, pinned folder, the file it showed.
type DockFileEntry = { path: string; size?: number; lines?: LineSpan; group?: string[]; asSource?: boolean }
const filesKept = new Map<string, { dir?: string; file?: DockFileEntry }>()
const filesPinned = new Map<string, string>()
const askTaken = new Map<string, number>()

const PIN_DIR_PREFIX = 'corral.dock.pinDir.'

function readPinnedDir(key: string): string | undefined {
  if (filesPinned.has(key)) return filesPinned.get(key)
  try {
    const saved = typeof localStorage !== 'undefined' ? localStorage.getItem(PIN_DIR_PREFIX + key) : null
    if (saved) {
      filesPinned.set(key, saved)
      return saved
    }
  } catch {
    /* storage unavailable */
  }
  return undefined
}

function writePinnedDir(key: string, dir: string | undefined) {
  if (dir) {
    filesPinned.set(key, dir)
    try {
      if (typeof localStorage !== 'undefined') localStorage.setItem(PIN_DIR_PREFIX + key, dir)
    } catch {
      /* storage unavailable */
    }
  } else {
    filesPinned.delete(key)
    try {
      if (typeof localStorage !== 'undefined') localStorage.removeItem(PIN_DIR_PREFIX + key)
    } catch {
      /* storage unavailable */
    }
  }
}

// The base the card names (the remote's default branch): asked as the card
// asks, for the tab to offer it.
function useBase(sid: string, pane: string, on: boolean, given?: string) {
  const [base, setBase] = useState<string | undefined>(given)
  useEffect(() => {
    if (given) return setBase(given)
    if (!on) return
    const ctl = new AbortController()
    api<{ base?: string }>('GET', `/api/sessions/${sid}/git` + (pane ? '?pane=' + encodeURIComponent(pane) : ''), undefined, { signal: ctl.signal, timeoutMs: 20000 }).then(
      (g) => !ctl.signal.aborted && setBase(g.base),
      () => {},
    )
    return () => ctl.abort()
  }, [sid, pane, on, given])
  return base
}

export function Dock({
  of,
  ident,
  pane,
  hostId,
  tab: tabAsked,
  onTab,
  info,
  turnEdits,
  terminal,
  start,
  ask,
  onInsert,
  onQuoteSelection,
  acts,
  review,
  over,
  expanded,
  canExpand,
  onExpand,
  width,
  onWidth,
  onClose,
  onUploadingChange,
  active,
}: {
  of: string // (the conversation: "<session> <pane>")
  pane: string // (its pane: of's, or a tmux session's conversation's own)
  hostId?: number
  ident: string // (the agent there now — its process and session: another, /resume or a new one in the pane, is shown anew)
  tab: DockTab
  onTab: (t: DockTab) => void
  info?: { data: CardData; acts: CardActs; quota?: ReactNode }
  turnEdits?: TurnDiffBundle | null
  terminal?: DockTerminalSpec
  start?: { against: ThreeScopeAgainst; base?: string; turnKey?: string; focusPath?: string; n: number }
  ask?: FilesAsk // (the Files tab asked for a file or a folder)
  onInsert: (path: string) => void // (a path put in the composer, from the Files tab)
  onQuoteSelection?: (formattedQuote: string) => void
  acts?: ChangesActs
  review?: ChangesReviewSend
  over: boolean // (over the thread, not beside it)
  expanded: number // (over the whole of the thread's column, this wide — the side list left in sight: for a screen wider than the dock; 0: not)
  canExpand: boolean // (the thread's column wider than the dock: something to expand to)
  onExpand: (v: boolean) => void
  width: number
  onWidth: (w: number) => void
  onClose: () => void
  onUploadingChange?: (count: number) => void
  active: boolean
}) {
  usePrefs()
  const toast = useToast()
  const tabs = DOCK_TABS
  const tab: DockTab = normalizeDockTab(tabAsked)
  const uid = useId()
  const sid = of.split(' ')[0]
  const [filesShown, setFilesShown] = useState(tab === 'files')
  useEffect(() => {
    if (tab === 'files') setFilesShown(true)
  }, [tab])
  const uploadingChangeRef = useRef(onUploadingChange)
  uploadingChangeRef.current = onUploadingChange
  useEffect(() => () => uploadingChangeRef.current?.(0), [])
  // When an overlay right dock closes (or returns beside the thread), nudge iOS
  // theme-color so Safari re-samples the status bar cleanly.
  const isOver = over || expanded > 0
  useEffect(() => {
    if (!isOver) return
    return () => refreshChromeColor()
  }, [isOver])
  const root = useRef<HTMLElement>(null)
  const tabKeys = (e: ReactKeyboardEvent) => {
    const i = tabs.indexOf(tab)
    const to = e.key === 'ArrowRight' ? tabs[(i + 1) % tabs.length] : e.key === 'ArrowLeft' ? tabs[(i + tabs.length - 1) % tabs.length] : e.key === 'Home' ? tabs[0] : e.key === 'End' ? tabs[tabs.length - 1] : null
    if (!to) return
    e.preventDefault()
    onTab(to)
    requestAnimationFrame(() => root.current?.querySelector<HTMLElement>(`[data-tab="${to}"]`)?.focus())
  }
  const onKey = (e: ReactKeyboardEvent) => {
    if (e.key !== 'Escape' || e.defaultPrevented) return
    e.preventDefault()
    e.stopPropagation()
    if (expanded) onExpand(false)
    else onClose()
  }
  const drag = (e: React.PointerEvent) => {
    e.preventDefault()
    const x0 = e.clientX
    const w0 = width
    const move = (ev: PointerEvent) => onWidth(Math.min(DOCK_W.max, Math.max(DOCK_W.min, w0 + (x0 - ev.clientX))))
    const up = () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', up)
      window.removeEventListener('pointercancel', up)
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', up)
    window.addEventListener('pointercancel', up)
  }
  const gripKeys = (e: ReactKeyboardEvent) => {
    const step = e.shiftKey ? 80 : 20
    const w = e.key === 'ArrowLeft' ? width + step : e.key === 'ArrowRight' ? width - step : e.key === 'Home' ? DOCK_W.max : e.key === 'End' ? DOCK_W.min : null
    if (w === null) return
    e.preventDefault()
    onWidth(Math.min(DOCK_W.max, Math.max(DOCK_W.min, w)))
  }
  return (
    <aside className={'convo-panel convo-tray' + (over || expanded ? ' is-over' : '') + (expanded ? ' is-expanded' : '')} style={{ width: expanded || width }} aria-label={t('dock.title')} ref={root} onKeyDown={onKey}>
      {!expanded && (
        <div
          className="convo-tray-grip"
          role="separator"
          aria-orientation="vertical"
          aria-label={t('dock.width')}
          aria-valuemin={DOCK_W.min}
          aria-valuemax={DOCK_W.max}
          aria-valuenow={width}
          tabIndex={0}
          onPointerDown={drag}
          onKeyDown={gripKeys}
        />
      )}
      <div className="convo-tray-head">
        <div className="convo-tray-tabs" role="tablist" aria-label={t('dock.title')} onKeyDown={tabKeys}>
          {tabs.map((k) => (
            <button
              key={k}
              type="button"
              role="tab"
              id={uid + 'tab-' + k}
              data-tab={k}
              className="convo-tray-tab"
              aria-selected={tab === k}
              aria-controls={uid + 'panel-' + k}
              tabIndex={tab === k ? 0 : -1}
              onClick={() => onTab(k)}
            >
              {k === 'changes' ? (
                <GitCompareArrows size={14} strokeWidth={1.75} />
              ) : k === 'files' ? (
                <FolderOpen size={14} strokeWidth={1.75} />
              ) : k === 'terminal' ? (
                <SquareTerminal size={14} strokeWidth={1.75} />
              ) : (
                <Info size={14} strokeWidth={1.75} />
              )}
              {t(TAB_WORD[k])}
            </button>
          ))}
        </div>
        {(canExpand || !!expanded) && (
          <button type="button" className="icon-btn convo-tray-expand" aria-pressed={!!expanded} onClick={() => onExpand(!expanded)} aria-label={t(expanded ? 'dock.collapse' : 'dock.expand')} title={t(expanded ? 'dock.collapse' : 'dock.expand')}>
            {expanded ? <Minimize2 size={16} strokeWidth={1.75} /> : <Maximize2 size={16} strokeWidth={1.75} />}
          </button>
        )}
        <button type="button" className="icon-btn convo-tray-close" onClick={onClose} aria-label={t('dock.close')} title={t('dock.close')}>
          <X size={16} strokeWidth={1.75} />
        </button>
      </div>
      {/* (Files kept once shown — its folder, an upload going — while another tab is: hidden, not gone.) */}
      {filesShown && (
        <div className="convo-tray-body" role="tabpanel" id={uid + 'panel-files'} aria-labelledby={uid + 'tab-files'} hidden={tab !== 'files'}>
          <DockFiles key={of + ' ' + ident} of={of} mem={of + ' ' + ident} sid={sid} hostId={hostId} pane={pane} ask={ask} onInsert={onInsert} onQuoteSelection={onQuoteSelection} onUploadingChange={onUploadingChange} active={active && tab === 'files'} />
        </div>
      )}
      <div className="convo-tray-body" role="tabpanel" id={tab === 'files' ? undefined : uid + 'panel-' + tab} aria-labelledby={tab === 'files' ? undefined : uid + 'tab-' + tab} hidden={tab === 'files'}>
        {tab === 'files' ? null : tab === 'info' ? (
          info ? (
            <div className="convo-tray-info">
              <div className="scard is-docked">
                <CardBody key={of + ' ' + ident} data={info.data} acts={info.acts} quota={info.quota} close={() => {}} docked />
              </div>
            </div>
          ) : null
        ) : tab === 'terminal' ? (
          terminal?.can ? (
            <div className="convo-tray-term">
              <PanelWindow
                key={'dock-term ' + of + ' ' + ident}
                sid={sid}
                agent={terminal.agent}
                active={active && tab === 'terminal'}
                keys={active && tab === 'terminal'}
                visible={active && tab === 'terminal'}
                press={terminal.press}
                onSettled={terminal.onSettled}
                onInput={terminal.onInput}
                toast={toast}
                live={{
                  bare: true,
                  onFull: terminal.onFull,
                  letters: terminal.letters,
                  who: terminal.who,
                  onLeave: () => root.current?.querySelector<HTMLElement>('[data-tab="terminal"]')?.focus(),
                }}
              />
            </div>
          ) : (
            <p className="convo-tray-note">{t('dock.noTerminal')}</p>
          )
        ) : (
          <DockChanges key={of + ' ' + ident} of={of} sid={sid} pane={pane} turnEdits={turnEdits} start={start} acts={acts} review={review} />
        )}
      </div>
    </aside>
  )
}

function splitDiffLines(text: string): string[] {
  if (!text) return []
  const normalized = text.endsWith('\n') ? text.slice(0, -1) : text
  return normalized.split('\n')
}

function formatCompactDiffPath(rawPath: string, root?: string): { name: string; dir: string } {
  let rel = rawPath
  const cleanRoot = (root ?? '').replace(/\/+$/, '')
  if (cleanRoot && rel.startsWith(cleanRoot + '/')) {
    rel = rel.slice(cleanRoot.length + 1)
  }
  const slash = rel.lastIndexOf('/')
  if (slash < 0) return { name: rel, dir: '' }
  const name = rel.slice(slash + 1)
  const rawDir = rel.slice(0, slash)
  if (!rawDir) return { name, dir: rel.startsWith('/') ? '/' : '' }
  const parts = rawDir.split('/').filter(Boolean)
  if (rawDir.startsWith('/') && parts.length > 2) {
    return { name, dir: '…/' + parts.slice(-2).join('/') }
  }
  if (!rawDir.startsWith('/') && parts.length > 3) {
    return { name, dir: '…/' + parts.slice(-2).join('/') }
  }
  return { name, dir: rawDir }
}

function TurnToolDiffBlock({ tl }: { tl: TurnDiffToolEdit }) {
  if (tl.same) return <div className="convo-hunk-gap">{t('convo.noChange')}</div>
  if (tl.patch?.length) return <Hunks hunks={tl.patch} cut={tl.patch_cut} className="is-whole" />
  if (tl.deleted) return <div className="convo-hunk-gap">{t('convo.deletedNoLines')}</div>
  if (tl.patch_cut) return <div className="convo-hunk-gap">{t('convo.patchCut')}</div>
  if (!tl.old && !tl.new) return <div className="convo-hunk-gap">{t('gch.noLines')}</div>
  const oldLines = splitDiffLines(tl.old ?? '')
  const newLines = splitDiffLines(tl.new ?? '')
  const syntheticHunk: ConvoHunk = {
    old_start: 0,
    new_start: 0,
    lines: [...oldLines.map((line) => '-' + line), ...newLines.map((line) => '+' + line)],
  }
  return <Hunks hunks={[syntheticHunk]} cut={tl.patch_cut} className="is-whole" />
}

// The Changes tab: genuine 3-scope diff (本轮改动 turn | 工作区 work | 对比 base).
function DockChanges({
  of,
  sid,
  pane,
  turnEdits,
  start,
  acts,
  review,
}: {
  of: string
  sid: string
  pane: string
  turnEdits?: TurnDiffBundle | null
  start?: { against: ThreeScopeAgainst; base?: string; turnKey?: string; focusPath?: string; n: number }
  acts?: ChangesActs
  review?: ChangesReviewSend
}) {
  const toast = useToast()
  const base = useBase(sid, pane, true, start?.base)
  const fresh = (s?: { n: number }) => !!s && tapTaken.get(of) !== s.n
  const [scope, setScope] = useState<ThreeScopeAgainst>(() =>
    resolveInitialDiffScope({
      requested: fresh(start) ? start!.against : undefined,
      remembered: scopeKept.get(of),
      hasTurnEdits: Boolean(turnEdits && turnEdits.files.length > 0),
      hasBase: Boolean(base || start?.base),
    }),
  )
  const gitAgainst: ChangesAgainst = scope === 'base' ? 'base' : 'work'
  const c = useChanges(sid, pane, gitAgainst)
  const [turnOpen, setTurnOpen] = useState<Record<string, boolean>>(() =>
    start?.focusPath ? { [start.focusPath]: true } : {},
  )
  const [turnCtxMenu, setTurnCtxMenu] = useState<{
    path: string
    deleted?: boolean
    isOpen: boolean
    anchor: DOMRect
    trigger: HTMLElement | null
  } | null>(null)
  const parentDirOf = (p: string) => {
    const clean = p.replace(/\/+$/, '')
    const i = clean.lastIndexOf('/')
    return i <= 0 ? '/' : clean.slice(0, i)
  }
  const turnBodyRef = useRef<HTMLDivElement>(null)
  const [focusedTurnPath, setFocusedTurnPath] = useState<string | null>(null)
  const lastTurnFocusRef = useRef<string>('')

  useEffect(() => {
    if (!start || !fresh(start)) return
    tapTaken.set(of, start.n)
    const nextScope = normalizeDiffScope(start.against, { hasBase: Boolean(base || start.base || c.read?.base) })
    setScope(nextScope)
    if (nextScope === 'work' || nextScope === 'base') {
      if (c.against !== nextScope) c.setAgainst(nextScope)
    }
    if (start.focusPath) {
      setTurnOpen((prev) => ({ ...prev, [start.focusPath!]: true }))
    }
  })

  useEffect(() => {
    if (scope !== 'turn' || !start?.focusPath || !turnEdits?.files.length) return
    const token = `${start.n}\0${start.focusPath}`
    if (lastTurnFocusRef.current === token) return
    const normFocus = start.focusPath.replace(/\/+$/, '')
    const hit =
      turnEdits.files.find((f) => f.path === normFocus) ??
      turnEdits.files.find((f) => normFocus.endsWith('/' + f.path) || f.path.endsWith('/' + normFocus))
    if (!hit) return
    lastTurnFocusRef.current = token
    setTurnOpen((prev) => ({ ...prev, [hit.path]: true }))
    setFocusedTurnPath(hit.path)
    const raf = requestAnimationFrame(() => {
      const box = turnBodyRef.current
      if (!box) return
      const sections = box.querySelectorAll<HTMLElement>('[data-diff-path]')
      for (const sec of sections) {
        if (sec.dataset.diffPath === hit.path) {
          sec.scrollIntoView({ block: 'nearest' })
          break
        }
      }
    })
    const timer = window.setTimeout(() => {
      setFocusedTurnPath((cur) => (cur === hit.path ? null : cur))
    }, 2400)
    return () => {
      cancelAnimationFrame(raf)
      window.clearTimeout(timer)
    }
  }, [scope, start?.focusPath, start?.n, turnEdits])

  useEffect(() => {
    scopeKept.set(of, scope)
    if ((scope === 'work' || scope === 'base') && c.against !== scope) {
      c.setAgainst(scope)
    }
  }, [of, scope, c])

  const shownBase = base ?? start?.base ?? c.read?.base
  const diffAdd = scope === 'turn' ? (turnEdits?.add ?? 0) : c.add
  const diffDel = scope === 'turn' ? (turnEdits?.del ?? 0) : c.del
  const hasDiffCounts = scope === 'turn' ? Boolean(turnEdits && turnEdits.files.length > 0) : Boolean(c.read?.repo && c.files.length > 0)
  const turnSummaryTitle =
    scope === 'turn'
      ? turnEdits
        ? t('gch.scopeTurnSummary', { n: turnEdits.totalFiles })
        : t('gch.scopeTurnEmpty')
      : c.sub ?? (c.root || '')

  return (
    <>
      <div className="convo-tray-scopes" title={turnSummaryTitle || undefined}>
        <div className="convo-tray-scope-seg" role="tablist" aria-label={t('gch.title')}>
          <button
            type="button"
            role="tab"
            className={'convo-tray-scope-btn' + (scope === 'turn' ? ' is-on' : '')}
            aria-selected={scope === 'turn'}
            onClick={() => setScope('turn')}
          >
            {t('gch.scopeTurn')}
          </button>
          <button
            type="button"
            role="tab"
            className={'convo-tray-scope-btn' + (scope === 'work' ? ' is-on' : '')}
            aria-selected={scope === 'work'}
            onClick={() => setScope('work')}
          >
            {t('gch.scopeWork')}
          </button>
          {shownBase && (
            <button
              type="button"
              role="tab"
              className={'convo-tray-scope-btn' + (scope === 'base' ? ' is-on' : '')}
              aria-selected={scope === 'base'}
              onClick={() => setScope('base')}
            >
              {t('card.vsBase', { base: shownBase })}
            </button>
          )}
        </div>
        <div className="convo-tray-scope-trail">
          {hasDiffCounts && (
            <span className="gch-counts convo-tray-scope-counts">
              <span className="gch-add">+{diffAdd}</span>{' '}
              <span className="gch-del">−{diffDel}</span>
            </span>
          )}
          {scope !== 'turn' && (
            <button
              type="button"
              className="icon-btn convo-tray-reload-btn"
              onClick={c.reload}
              aria-label={t('preview.reload')}
              title={t('preview.reload')}
            >
              <RotateCw size={13} strokeWidth={1.75} aria-hidden="true" />
            </button>
          )}
        </div>
      </div>
      {scope === 'turn' ? (
        <div ref={turnBodyRef} className={'gch term-vars ' + (isDark() ? 'dark' : 'light') + ' is-docked'}>
          {turnEdits?.missingRequestedTurn ? (
            <div className="gch-note gch-turn-missing">
              <p>{t('gch.scopeTurnMissing')}</p>
              <button type="button" className="btn" onClick={() => setScope('work')}>
                {t('gch.switchToWork')}
              </button>
            </div>
          ) : !turnEdits || turnEdits.files.length === 0 ? (
            <p className="gch-note">{t('gch.scopeTurnEmpty')}</p>
          ) : (
            <>
              {turnEdits.files.map((f) => {
                const isOpen = turnOpen[f.path] ?? (turnEdits.files.length <= 5)
                const { name, dir } = formatCompactDiffPath(f.path, c.read?.root)
                return (
                  <section
                    key={f.path}
                    className={'gch-file' + (focusedTurnPath === f.path ? ' is-focused-file' : '')}
                    data-diff-path={f.path}
                  >
                    <div
                      className="gch-file-head"
                      onContextMenu={(e) => {
                        if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                        e.preventDefault()
                        e.stopPropagation()
                        setTurnCtxMenu({
                          path: f.path,
                          deleted: f.deleted,
                          isOpen,
                          anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                          trigger: e.currentTarget.querySelector<HTMLElement>('.gch-file-btn') ?? e.currentTarget,
                        })
                      }}
                    >
                      <button
                        type="button"
                        className="gch-file-btn"
                        aria-expanded={isOpen}
                        onClick={() => setTurnOpen((prev) => ({ ...prev, [f.path]: !isOpen }))}
                        title={f.path}
                      >
                        <ChevronRight size={14} className="gch-chev" aria-hidden="true" />
                        <span className={'gch-st ' + (f.deleted ? 'is-D' : 'is-M')}>{f.deleted ? 'D' : 'M'}</span>
                        <span className="gch-path is-name-first">
                          <span className="gch-name">{name}</span>
                          {dir && <span className="gch-dir">{dir}</span>}
                        </span>
                        <span className="gch-counts">
                          <span className="gch-add">+{f.add}</span>{' '}
                          <span className="gch-del">−{f.del}</span>
                        </span>
                      </button>
                      {acts?.view && !f.deleted && (
                        <button
                          type="button"
                          className="icon-btn gch-file-tool"
                          onClick={() => acts.view!(f.path)}
                          aria-label={t('gch.open')}
                          title={t('gch.open')}
                        >
                          <Eye size={16} />
                        </button>
                      )}
                    </div>
                    {isOpen && (
                      <div className="convo-tray-turn-diff">
                        {f.tools.map((tl, idx) => (
                          <div key={tl.id ? `${tl.id}-${idx}` : idx} className="convo-panel-edit">
                            {f.tools.length > 1 && <div className="convo-hunk-gap">{t('convo.editN', { n: idx + 1 })}</div>}
                            <TurnToolDiffBlock tl={tl} />
                          </div>
                        ))}
                      </div>
                    )}
                  </section>
                )
              })}
            </>
          )}
        </div>
      ) : (
        <ChangesBody
          c={c}
          base={shownBase}
          acts={acts}
          review={review}
          focusPath={start?.focusPath}
          focusNonce={start?.n}
          className="is-docked is-scoped"
        />
      )}
      {turnCtxMenu && (
        <MenuLayer
          label={turnCtxMenu.path}
          heading={turnCtxMenu.path}
          anchor={turnCtxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => turnCtxMenu.trigger}
          items={[
            acts?.view && !turnCtxMenu.deleted
              ? {
                  label: t('gch.open'),
                  icon: <Eye size={16} />,
                  onSelect: () => acts.view!(turnCtxMenu.path),
                }
              : null,
            (acts?.reveal || acts?.open) && !turnCtxMenu.deleted
              ? {
                  label: t('convo.path.reveal'),
                  icon: <FolderOpen size={16} />,
                  onSelect: () => {
                    if (acts.reveal) acts.reveal(turnCtxMenu.path)
                    else acts.open!(parentDirOf(turnCtxMenu.path))
                  },
                }
              : null,
            {
              label: turnCtxMenu.isOpen
                ? t('convo.shell.collapse')
                : getLang().startsWith('zh')
                  ? '展开差异'
                  : 'Expand diff',
              icon: turnCtxMenu.isOpen ? <ChevronDown size={16} /> : <ChevronRight size={16} />,
              separator: Boolean(!turnCtxMenu.deleted && (acts?.view || acts?.reveal || acts?.open)),
              onSelect: () =>
                setTurnOpen((prev) => ({ ...prev, [turnCtxMenu.path]: !turnCtxMenu.isOpen })),
            },
            {
              label: t('convo.path.copy'),
              icon: <Copy size={16} />,
              separator: true,
              onSelect: () => {
                void copyText(turnCtxMenu.path).then((ok) => {
                  if (ok) toast(t('common.copied'))
                })
              },
            },
          ].filter(Boolean) as MenuItem[]}
          onClose={() => setTurnCtxMenu(null)}
        />
      )}
    </>
  )
}

function normalizeGitStatus(raw: string | undefined): GitFileStatus | null {
  const ch = (raw ?? '').trim().toUpperCase().slice(0, 1)
  if (ch === 'M' || ch === 'A' || ch === 'D' || ch === 'R' || ch === 'U' || ch === '?') return ch
  if (ch === 'C') return 'A'
  if (ch === 'T') return 'M'
  return null
}

function joinGitRoot(root: string, rel: string): string {
  const r = root.replace(/\/+$/, '')
  const p = rel.replace(/^\/+/, '').replace(/\/+$/, '')
  return r ? (p ? `${r}/${p}` : r) : `/${p}`
}

// The Files tab: supports pinning the current browsed directory across refreshes
// and tab switches, or unpinning to follow the agent's live working directory.
// Opens raster images and SVGs directly in DockImagePreview (non-blocking) with
// on-demand PictureDialog fullscreen lightbox.
function DockFiles({
  of,
  mem,
  sid,
  hostId,
  pane,
  ask,
  onInsert,
  onQuoteSelection,
  onUploadingChange,
  active,
}: {
  of: string
  mem: string
  sid: string
  hostId?: number
  pane: string
  ask?: FilesAsk
  onInsert: (path: string) => void
  onQuoteSelection?: (formattedQuote: string) => void
  onUploadingChange?: (count: number) => void
  active: boolean
}) {
  const root = useRef<HTMLDivElement>(null)
  const kept = filesKept.get(mem) ?? {}
  const [pinnedDir, setPinnedDir] = useState<string | undefined>(() => readPinnedDir(mem))
  const [curDir, setCurDir] = useState<string | undefined>(() => pinnedDir ?? kept.dir)
  const [gitTick, setGitTick] = useState(0)
  const [gitStatusByPath, setGitStatusByPath] = useState<ReadonlyMap<string, GitFileStatus> | undefined>(undefined)
  const [lightbox, setLightbox] = useState<{ path: string; size?: number; group?: string[] } | null>(null)
  const fresh = !!ask && askTaken.get(of) !== ask.n
  const [view, setView] = useState(() => {
    if (fresh) askTaken.set(of, ask!.n)
    return fresh
      ? fromAsk(ask!, kept)
      : { start: pinnedDir ?? kept.dir ?? null, reveal: undefined as string | undefined, file: kept.file, n: 0, asked: 0 }
  })
  useEffect(() => {
    if (!ask || askTaken.get(of) === ask.n) return
    askTaken.set(of, ask.n)
    setView((v) => {
      const a = fromAsk(ask, filesKept.get(mem) ?? {})
      return ask.kind === 'file' ? { ...v, file: a.file, asked: v.asked + 1 } : { ...a, n: v.n + 1, asked: v.asked }
    })
  }, [ask, of, mem])
  useEffect(() => void filesKept.set(mem, { ...(filesKept.get(mem) ?? {}), file: view.file }), [mem, view.file])
  const [cwd, setCwd] = useState<string | null | undefined>(view.start || view.reveal ? null : pane ? undefined : null)
  useEffect(() => {
    if (cwd !== undefined) return
    const ctl = new AbortController()
    api<{ path?: string }>('GET', `/api/sessions/${sid}/files/cwd?pane=` + encodeURIComponent(pane), undefined, { signal: ctl.signal, timeoutMs: 12000 }).then(
      (r) => !ctl.signal.aborted && setCwd(r.path || null),
      () => !ctl.signal.aborted && setCwd(null),
    )
    return () => ctl.abort()
  }, [cwd, sid, pane])

  useEffect(() => {
    if (!active || !sid) return
    const ctl = new AbortController()
    const qs = new URLSearchParams({ pane, against: 'work' }).toString()
    api<{ repo?: boolean; root?: string; files?: { path: string; status?: string }[]; untracked?: string[] }>(
      'GET',
      `/api/sessions/${sid}/git/changes?${qs}`,
      undefined,
      { signal: ctl.signal, timeoutMs: 15000 },
    ).then(
      (res) => {
        if (ctl.signal.aborted) return
        if (!res?.repo || !res.root) {
          setGitStatusByPath(undefined)
          return
        }
        const map = new Map<string, GitFileStatus>()
        for (const f of res.files ?? []) {
          const st = normalizeGitStatus(f.status)
          if (st && f.path) map.set(joinGitRoot(res.root, f.path), st)
        }
        for (const u of res.untracked ?? []) {
          if (u) map.set(joinGitRoot(res.root, u), '?')
        }
        setGitStatusByPath(map.size > 0 ? map : undefined)
      },
      () => {},
    )
    return () => ctl.abort()
  }, [active, sid, pane, gitTick])

  // eslint-disable-next-line react-hooks/exhaustive-deps
  const unknown = useMemo(() => cwd === null && !view.start && !view.reveal && !filesKept.get(mem)?.dir && !pinnedDir, [cwd])
  if (cwd === undefined) return <p className="convo-tray-note">{t('common.loading')}</p>
  const back = () => {
    setView((v) => ({ ...v, file: undefined }))
    requestAnimationFrame(() => root.current?.querySelector<HTMLElement>('.files-list button, .crumb')?.focus())
  }
  const activeDir = curDir ?? pinnedDir ?? cwd ?? ''
  const isPinnedHere = Boolean(pinnedDir && (!activeDir || pinnedDir === activeDir))
  const togglePinDir = () => {
    if (isPinnedHere) {
      writePinnedDir(mem, undefined)
      setPinnedDir(undefined)
      if (cwd) {
        setView((v) => ({ ...v, start: cwd, reveal: undefined, n: v.n + 1 }))
      }
    } else if (activeDir) {
      writePinnedDir(mem, activeDir)
      setPinnedDir(activeDir)
    }
  }
  const showDockImage = Boolean(
    view.file &&
      (isRasterImagePath(view.file.path) ||
        isLogPic(view.file.path) ||
        (isSvgPath(view.file.path) && !view.file.lines && !view.file.asSource)),
  )
  return (
    <>
      <div className="convo-tray-files" hidden={!!view.file} ref={root}>
        {unknown && <p className="convo-tray-hint">{t('dock.noCwd')}</p>}
        <FilesBrowser
          sessionId={sid}
          hostId={hostId}
          start={view.start ?? pinnedDir ?? cwd}
          reveal={view.reveal}
          insertTarget="composer"
          gitStatusByPath={gitStatusByPath}
          pinControl={{
            pinned: isPinnedHere,
            disabled: !activeDir && !pinnedDir,
            title: isPinnedHere
              ? t('dock.unpinDir')
              : pinnedDir
                ? t('dock.pinnedDirLabel', { dir: pinnedDir })
                : t('dock.pinDir'),
            onToggle: togglePinDir,
          }}
          onRefresh={() => setGitTick((n) => n + 1)}
          pane={pane || null}
          go={view.n}
          active={active}
          onPath={(p) => {
            setCurDir(p)
            filesKept.set(mem, { ...(filesKept.get(mem) ?? {}), dir: p })
          }}
          onInsert={onInsert}
          onFile={(p, size) => setView((v) => ({ ...v, file: { path: p, size } }))}
          onImage={(p, size, group) => setView((v) => ({ ...v, file: { path: p, size, group } }))}
          onUploadingChange={onUploadingChange}
        />
      </div>
      {view.file && showDockImage && (
        <DockImagePreview
          key={view.file.path}
          sid={sid}
          path={view.file.path}
          size={view.file.size}
          group={view.file.group}
          onGo={(nextPath) =>
            setView((v) => (v.file ? { ...v, file: { ...v.file, path: nextPath, size: undefined } } : v))
          }
          onClose={back}
          onReveal={
            isLogPic(view.file.path)
              ? undefined
              : () => setView((v) => ({ start: null, reveal: v.file!.path, file: undefined, n: v.n + 1, asked: v.asked }))
          }
          onInsert={onInsert}
          onFullscreen={(opts) => setLightbox(opts)}
          onViewSource={
            isSvgPath(view.file.path)
              ? () => setView((v) => (v.file ? { ...v, file: { ...v.file, asSource: true } } : v))
              : undefined
          }
        />
      )}
      {view.file && !showDockImage && (
        <TextPreview
          key={view.file.path + ':' + (view.file.lines?.from ?? '') + ':' + (view.file.asSource ? 'src' : '')}
          sid={sid}
          path={view.file.path}
          size={view.file.size}
          lines={view.file.lines}
          asked={view.asked}
          initialRaw={Boolean(view.file.asSource)}
          docked
          onClose={back}
          onReveal={() => setView((v) => ({ start: null, reveal: v.file!.path, file: undefined, n: v.n + 1, asked: v.asked }))}
          onQuoteSelection={onQuoteSelection}
        />
      )}
      {lightbox && (
        <LazyDialogSlot reset={LazyPictureDialog.reset} onError={() => setLightbox(null)}>
          <LazyPictureDialog
            sid={sid}
            path={lightbox.path}
            size={lightbox.size}
            group={lightbox.group}
            onGo={(nextPath) => setLightbox((cur) => (cur ? { ...cur, path: nextPath, size: undefined } : cur))}
            onReveal={
              isLogPic(lightbox.path)
                ? undefined
                : () => {
                    const p = lightbox.path
                    setLightbox(null)
                    setView((v) => ({ start: null, reveal: p, file: undefined, n: v.n + 1, asked: v.asked }))
                  }
            }
            onClose={() => setLightbox(null)}
          />
        </LazyDialogSlot>
      )}
    </>
  )
}

function fromAsk(a: FilesAsk, kept: { dir?: string }): { start: string | null; reveal?: string; file?: DockFileEntry; n: number; asked: number } {
  if (a.kind === 'file') return { start: kept.dir ?? null, reveal: undefined, file: { path: a.path, lines: a.lines, group: a.group }, n: 0, asked: 0 }
  if (a.kind === 'open') return { start: a.path, reveal: undefined, file: undefined, n: 0, asked: 0 }
  return { start: null, reveal: a.path, file: undefined, n: 0, asked: 0 }
}
