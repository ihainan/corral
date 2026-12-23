import { useEffect, useMemo, useRef, useState } from 'react'
import '@xterm/xterm/css/xterm.css'
import { Terminal } from '@xterm/xterm'
import { Unicode11Addon } from '@xterm/addon-unicode11'
import { ChevronLeft, Download, Film, Maximize2, MoreHorizontal, Pause, Play, RotateCw, Trash2 } from 'lucide-react'
import { api, ApiError, authGen, errorText, onAuthChange, type Recording } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { formatDateTime, formatParen, formatTimeOfDay, joinLabel, t } from '../i18n'
import { navigate } from '../router'
import { PhoneBack, useSession } from '../app'
import { AppLink } from '../components/AppLink'
import { setChromeColor, termScheme, usePrefs } from '../prefs'
import { holdTermMode } from '../terminal/chatSend'
import { remeasureTerminalOnFontLoad } from '../terminal/termFont'
import { chromeVars } from '../terminal/themes'
import { formatSize } from '../terminal/FilesDialog'
import { Confirm, EmptyState, LoadError, Menu, isCoarse, useMedia, useToast } from '../components/ui'
import { local } from '../storage'
import { deskRowKey, shouldActivateDeskRowOnClick, shouldActivateDeskRowOnDoubleClick, useCoarse, useDeskPages } from '../workbench'
import { byDay, clockText, durationText, spanFrom, type DaySpan } from './pageText'
import { openSettingsModal } from './settingsModal'

const FONT_STACK = "'JetBrains Mono', 'SFMono-Regular', Menlo, Consolas, 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', monospace"

export function formatDuration(secs: number): string {
  const s = Math.max(0, Math.floor(secs))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const pad = (n: number) => String(n).padStart(2, '0')
  return h > 0 ? `${h}:${pad(m)}:${pad(s % 60)}` : `${m}:${pad(s % 60)}`
}

export function recordingSessionLabel(r: { host_name: string; session_name?: string }): {
  host: string
  session: string
  combined: string
} {
  const host = r.host_name || ''
  const session = (r.session_name ?? '').trim()
  const combined = session && session !== host ? `${host} · ${session}` : host
  return { host, session: session !== host ? session : '', combined }
}

export function playerDurationInfo(opts: {
  pos: number
  total: number
  actualTotal: number
  skipIdle: boolean
}): {
  compressed: boolean
  posText: string
  totalText: string
  actualText: string
} {
  const posText = formatDuration(opts.pos)
  const totalText = formatDuration(opts.total)
  const actual = Math.max(opts.actualTotal, opts.total)
  const actualText = formatDuration(actual)
  const compressed = opts.skipIdle && actual > opts.total + 0.5 && actualText !== totalText
  return { compressed, posText, totalText, actualText }
}

type Choice = { id: number; name: string; owner?: string }
type List = { recordings: Recording[]; enabled: boolean; days: number; hosts?: Choice[]; owners?: Choice[] }
// What the list is narrowed to (pages-1105 3.1): a host, an owner (an
// admin's), a span of days back — the gateway narrows it, whole.
type Filter = { host: number; owner: number; span: DaySpan }
const NO_FILTER: Filter = { host: 0, owner: 0, span: 'all' }
const sameFilter = (a: Filter, b: Filter) => a.host === b.host && a.owner === b.owner && a.span === b.span

const CAST_TIMEOUT_MS = 120_000

// The list as it was left for a recording (pages-1105 2.2): its pages read,
// what it was narrowed to, and the one opened, to come back to — this page's
// life only, and only for the account it was read for. What changed since
// (one ended, one started) comes in with the first page, read again.
// (Kept for one sign-in: signed out and in again — the same account, its role
// changed say — it is read anew: review cfcc12c.)
let kept: { gen: number; filter: Filter; list: List; more: boolean; opened: string; choices: { hosts: Choice[]; owners: Choice[] } } | null = null
// The first page read again, over what was kept: the newer as it is now, then
// the older pages as they were — only where the two meet. A first page that
// is all there is now is the list (what is not in it is gone); one that does
// not reach what was kept leaves a gap: the list starts again from it
// (null).
function overKept(fresh: Recording[], prev: Recording[], whole: boolean): Recording[] | null {
  if (whole) return null
  const ids = new Set(fresh.map((r) => r.id))
  if (prev.length > 0 && !prev.some((r) => ids.has(r.id))) return null
  const last = fresh[fresh.length - 1]
  const older = (r: Recording) => r.started_at < last.started_at || (r.started_at === last.started_at && r.id > last.id)
  return [...fresh, ...prev.filter((r) => !ids.has(r.id) && older(r))]
}

export function RecordingsPage() {
  const { me } = useSession()
  const toast = useToast()
  const back = kept && kept.gen === authGen() ? kept : null
  const [filter, setFilter] = useState<Filter>(back?.filter ?? NO_FILTER)
  const [choices, setChoices] = useState(back?.choices ?? { hosts: [], owners: [] })
  const [list, setList] = useState<List | null>(back?.list ?? null)
  const [failed, setFailed] = useState(false)
  const [more, setMore] = useState(back?.more ?? false) // an older page may exist
  const [refreshing, setRefreshing] = useState(false)
  const [loadingMore, setLoadingMore] = useState(false)
  const [dialog, setDialog] = useState<React.ReactNode>(null)
  const admin = me?.role === 'admin'
  const PAGE = 100 // as the server sends
  const query = (f: Filter) => {
    const q = new URLSearchParams()
    if (f.host) q.set('host_id', String(f.host))
    if (f.owner) q.set('owner_id', String(f.owner))
    const from = spanFrom(f.span)
    if (from) q.set('from', String(from))
    return q
  }
  // Each reading of the list its own number: one for an older filter, or an
  // older page of one, is dropped when it comes.
  const seq = useRef(0)
  const loadMoreCtl = useRef<AbortController | null>(null)
  const reqState = useRef<{ keep: boolean; filter: Filter }>({ keep: !!back, filter: back?.filter ?? NO_FILTER })
  const ctlRef = useRef<LoadRetryController | null>(null)
  // (Kept as it is now, whenever it changes: what leaving finds.)
  const opened = useRef(back?.opened ?? '')
  const listRef = useRef(list)
  listRef.current = list

  useEffect(() => {
    const ctl = createLoadRetryController<List>({
      load: (signal) => {
        const q = query(reqState.current.filter)
        q.set('choices', '1')
        return api<List>('GET', '/api/recordings?' + q, undefined, { timeoutMs: 15000, signal, noEarlyRetry: true })
      },
      hasData: () => listRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onStart: () => {
        setRefreshing(true)
        setLoadingMore(false)
      },
      onSettled: () => {
        setRefreshing(false)
      },
      onSuccess: (l) => {
        if (!l || typeof l !== 'object' || !Array.isArray(l.recordings)) throw new Error('invalid recordings payload')
        const { keep, filter: f } = reqState.current
        setFailed(false)
        setChoices({ hosts: l.hosts ?? [], owners: l.owners ?? [] })
        const full = l.recordings.length === PAGE
        // (A span of days is today's, read again: what was kept may be of
        // days now out of it — review cd07bb9 —: those left out, the rest kept
        // with the pages read, as with no span — the row come back to among them: review of UI 12.)
        const from = spanFrom(f.span)
        const prev = listRef.current ? listRef.current.recordings.filter((r) => r.started_at >= from) : []
        const merged = keep && listRef.current ? overKept(l.recordings, prev, !full) : null
        if (merged && merged !== l.recordings) {
          const next = { ...l, recordings: merged }
          listRef.current = next
          setList(next)
        } else {
          listRef.current = l
          setList(l)
          setMore(full)
        }
        // (Back from a recording: the row opened kept in sight as the newer come in above it.)
        if (keep && back?.opened)
          requestAnimationFrame(() => {
            const row = document.querySelector<HTMLElement>(`[data-rec="${CSS.escape(back.opened)}"]`)
            row?.scrollIntoView({ block: 'center' })
            if (row?.tagName === 'TR' && (!document.activeElement || document.activeElement === document.body)) row.focus({ preventScroll: true }) // (the keys back on it: review of UI 12)
          })
      },
      onError: () => {
        setFailed(true)
      },
    })
    ctlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    const offAuth = onAuthChange(() => {
      seq.current++
      loadMoreCtl.current?.abort()
      loadMoreCtl.current = null
      kept = null
    })
    ctl.trigger()
    return () => {
      seq.current++
      loadMoreCtl.current?.abort()
      loadMoreCtl.current = null
      offAuth()
      unbind()
      if (ctlRef.current === ctl) ctlRef.current = null
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // keep: what was read before stays below the first page (coming back);
  // otherwise the list starts again from the first page (refresh, a filter, a delete).
  const load = (keep = false, f = filter, resetForFilter = false) => {
    seq.current++
    loadMoreCtl.current?.abort()
    loadMoreCtl.current = null
    reqState.current = { keep, filter: f }
    setLoadingMore(false) // (a page asked for before is dropped when it comes: nothing waits on it)
    const ctl = ctlRef.current
    if (!ctl) return
    if (resetForFilter) {
      setFailed(false)
      ctl.reset()
      ctl.trigger({ force: true })
    } else if (listRef.current === null) {
      ctl.retryNow()
    } else {
      setFailed(false)
      ctl.reset()
      ctl.trigger({ force: true })
    }
  }
  const narrow = (f: Filter) => {
    if (sameFilter(f, filter)) return
    setFilter(f)
    listRef.current = null
    setList(null)
    setMore(false)
    setLoadingMore(false) // (an older filter's page still coming holds nothing up)
    load(false, f, true)
  }
  useEffect(() => {
    if (list) kept = { gen: authGen(), filter, list, more, opened: opened.current, choices }
  }, [list, more, filter, choices])
  // (Back from a recording: the row opened, in sight again.)
  useEffect(() => {
    if (!back?.opened) return
    const row = document.querySelector<HTMLElement>(`[data-rec="${CSS.escape(back.opened)}"]`)
    row?.scrollIntoView({ block: 'center' })
    if (row?.tagName === 'TR') row.focus({ preventScroll: true }) // (a table's row: the keys back on it)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  const loadMore = async () => {
    // (Not while the list is read again: its older pages would follow the old one's last — review a5cd0ee.)
    if (!list || loadingMore || refreshing) return
    const n = seq.current
    const gen = authGen()
    loadMoreCtl.current?.abort()
    const ctl = new AbortController()
    loadMoreCtl.current = ctl
    const last = list.recordings[list.recordings.length - 1]
    setLoadingMore(true)
    try {
      const q = query(filter)
      q.set('before', String(last.started_at))
      q.set('after_id', last.id)
      const l = await api<List>('GET', '/api/recordings?' + q, undefined, { signal: ctl.signal })
      if (n !== seq.current || gen !== authGen() || ctl.signal.aborted) return
      setList((prev) => {
        if (!prev) return l
        const seen = new Set(prev.recordings.map((r) => r.id))
        return { ...prev, recordings: [...prev.recordings, ...l.recordings.filter((r) => !seen.has(r.id))] }
      })
      setMore(l.recordings.length === PAGE)
    } catch (e) {
      if (n === seq.current && gen === authGen() && !ctl.signal.aborted) toast(errorText(e), true)
    } finally {
      if (loadMoreCtl.current === ctl) loadMoreCtl.current = null
      if (n === seq.current && gen === authGen() && !ctl.signal.aborted) setLoadingMore(false)
    }
  }
  const filtered = !sameFilter(filter, NO_FILTER)
  // (The choices offered: those there are recordings of, and the one chosen
  // even if none is left of it now.)
  const offer = (cs: Choice[], id: number) => {
    const all = id && !cs.some((c) => c.id === id) ? [...cs, { id, name: '#' + id }] : cs
    // (Two of one name told apart: by whose, else by number — review cd07bb9.)
    const named = new Map<string, number>()
    for (const c of all) named.set(c.name, (named.get(c.name) ?? 0) + 1)
    const first = all.map((c) => ((named.get(c.name) ?? 0) > 1 && c.owner && admin ? { ...c, name: formatParen(c.name, c.owner) } : c))
    const again = new Map<string, number>()
    for (const c of first) again.set(c.name, (again.get(c.name) ?? 0) + 1)
    return first.map((c) => ((again.get(c.name) ?? 0) > 1 || ((named.get(c.name) ?? 0) > 1 && !(c.owner && admin)) ? { ...c, name: formatParen(c.name, `#${c.id}`) } : c))
  }
  const recMenu = (r: Recording) => [
    { label: t('rec.download'), icon: <Download size={16} />, href: `/api/recordings/${r.id}/cast?download=1` },
    r.ended_at === 0
      ? null
      : {
          label: t('common.delete'),
          icon: <Trash2 size={16} />,
          danger: true,
          separator: true,
          onSelect: () =>
            setDialog(
              <Confirm
                title={t('rec.deleteTitle')}
                body={t('rec.deleteBody', { host: r.host_name, who: r.owner_name })}
                confirm={t('common.delete')}
                danger
                onClose={() => setDialog(null)}
                onConfirm={async () => {
                  await api('DELETE', '/api/recordings/' + r.id)
                  toast(t('rec.deleted'))
                  load()
                }}
              />,
            ),
        },
  ]
  const tools = (list || filtered) && (choices.hosts.length > 1 || choices.owners.length > 1 || filtered || (list?.recordings.length ?? 0) > 10) && (
    <div className="page-tools rec-tools">
      <select className="select" value={filter.host} onChange={(e) => narrow({ ...filter, host: Number(e.target.value) })} aria-label={t('rec.byHost')}>
        <option value={0}>{t('rec.allHosts')}</option>
        {offer(choices.hosts, filter.host).map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
      </select>
      {admin && (
        <select className="select" value={filter.owner} onChange={(e) => narrow({ ...filter, owner: Number(e.target.value) })} aria-label={t('rec.byOwner')}>
          <option value={0}>{t('rec.allOwners')}</option>
          {offer(choices.owners, filter.owner).map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
        </select>
      )}
      <select className="select" value={filter.span} onChange={(e) => narrow({ ...filter, span: e.target.value as DaySpan })} aria-label={t('rec.bySpan')}>
        {(['all', 'today', '7d', '30d'] as const).map((sp) => <option key={sp} value={sp}>{t(`span.${sp}` as const)}</option>)}
      </select>
    </div>
  )
  // A desktop's (UI 12): the filters in the toolbar, each day's recordings rows of a table (host and whose, when it
  // began, how long, how big); a row chosen by a click or ↑↓, played by a double click or Return.
  const desk = useDeskPages()
  const coarse = useCoarse()
  const rowPointerType = useRef<string | null>(null)
  const [sel, setSel] = useState(back?.opened ?? '') // (back from one: it, chosen)
  const pageEl = useRef<HTMLElement>(null)
  if (desk) {
    const flat = list?.recordings ?? []
    const at = flat.findIndex((r) => r.id === sel)
    const open = (r: Recording) => {
      opened.current = r.id
      if (kept) kept.opened = r.id
      navigate('/recordings/' + r.id)
    }
    const go = (i: number) => {
      const r = flat[Math.max(0, Math.min(flat.length - 1, i))]
      if (!r) return
      setSel(r.id)
      pageEl.current?.querySelector<HTMLElement>(`tr[data-rec="${CSS.escape(r.id)}"]`)?.focus()
    }
    return (
      <>
      <main className="page page-desk" ref={pageEl}>
        <div className="desk-bar">
          <h1>{t('rec.title')}</h1>
          {list && list.recordings.length > 0 && !more && <span className="desk-n">{list.recordings.length}</span>}
          <div className="spacer" />
          {(list || filtered) && (
            <div className="desk-filters">
              <select className="select" value={filter.host} onChange={(e) => narrow({ ...filter, host: Number(e.target.value) })} aria-label={t('rec.byHost')}>
                <option value={0}>{t('rec.allHosts')}</option>
                {offer(choices.hosts, filter.host).map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
              </select>
              {admin && (
                <select className="select" value={filter.owner} onChange={(e) => narrow({ ...filter, owner: Number(e.target.value) })} aria-label={t('rec.byOwner')}>
                  <option value={0}>{t('rec.allOwners')}</option>
                  {offer(choices.owners, filter.owner).map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
                </select>
              )}
              <select className="select" value={filter.span} onChange={(e) => narrow({ ...filter, span: e.target.value as DaySpan })} aria-label={t('rec.bySpan')}>
                {(['all', 'today', '7d', '30d'] as const).map((sp) => <option key={sp} value={sp}>{t(`span.${sp}` as const)}</option>)}
              </select>
            </div>
          )}
          <button type="button" className="icon-btn" onClick={() => load()} disabled={refreshing} aria-label={t('rec.refresh')} title={t('rec.refresh')}>
            <RotateCw size={15} className={refreshing ? 'spin' : undefined} />
          </button>
        </div>
        <div className="desk-body">
          {list && (
            <p className="desk-lead">
              {list.enabled ? t('rec.leadOn', { days: list.days }) : t('rec.leadOff')}
              {list.enabled && (admin ? t('rec.leadAdmin') : t('rec.leadMember'))}
            </p>
          )}
          {failed && <LoadError text={list ? t('rec.refreshFailed') : undefined} onRetry={() => load()} />}
          {list === null ? (
            !failed && <p className="loading">{t('common.loading')}</p>
          ) : list.recordings.length === 0 && filtered ? (
            <p className="page-none">
              {t('rec.noMatch')}{' '}
              <button type="button" className="link-btn" onClick={() => narrow(NO_FILTER)}>{t('common.clearFilters')}</button>
            </p>
          ) : list.recordings.length === 0 ? (
            <EmptyState
              icon={<Film size={20} strokeWidth={1.75} />}
              title={t('rec.empty')}
              body={
                list.enabled
                  ? t('rec.emptyOnBody')
                  : admin
                    ? t('rec.emptyOffAdminBody')
                    : t('rec.emptyOffMemberBody')
              }
              action={
                list.enabled ? (
                  <AppLink className="btn btn-primary" href="/">{t('rec.emptyOpenHosts')}</AppLink>
                ) : admin ? (
                  <button type="button" className="btn btn-primary" onClick={() => openSettingsModal('sysconf', 'storage')}>
                    {t('rec.emptyOpenSettings')}
                  </button>
                ) : undefined
              }
            />
          ) : null}
        </div>
        {flat.length > 0 && (
          <>
            <table className="desk-table desk-recs" aria-label={t('rec.title')}>
              <thead>
                <tr>
                  <th>{t('rec.col.host')}</th>
                  <th className="desk-col-time">{t('rec.col.start')}</th>
                  <th className="desk-col-len">{t('rec.col.length')}</th>
                  <th className="desk-col-size">{t('rec.col.size')}</th>
                  {admin && <th className="desk-col-menu"><span className="sr-only">{t('common.more')}</span></th>}
                </tr>
              </thead>
              {byDay(flat, (r) => r.started_at).map((g) => (
                <tbody
                  key={g.key}
                  onKeyDown={(e) => {
                    const on = deskRowKey(e)
                    if (!on) return
                    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
                      e.preventDefault()
                      go(at < 0 ? 0 : at + (e.key === 'ArrowDown' ? 1 : -1))
                    } else if (e.key === 'Home' || e.key === 'End') {
                      e.preventDefault()
                      go(e.key === 'Home' ? 0 : flat.length - 1)
                    } else if (e.key === 'Enter' && on === 'row' && at >= 0) {
                      e.preventDefault()
                      open(flat[at])
                    }
                  }}
                >
                  <tr className="desk-group">
                    <th colSpan={admin ? 5 : 4} scope="colgroup">{g.heading}</th>
                  </tr>
                  {g.items.map((r) => {
                    const live = r.ended_at === 0
                    const dur = (live ? Date.now() / 1000 : r.ended_at) - r.started_at
                    const on = r.id === sel
                    return (
                      <tr
                        key={r.id}
                        data-rec={r.id}
                        className={on ? 'is-sel' : undefined}
                        aria-selected={on}
                        tabIndex={on || (at < 0 && r.id === flat[0].id) ? 0 : -1}
                        title={t(coarse ? 'rec.rowHintTouch' : 'rec.rowHint')}
                        onPointerDown={(e) => {
                          rowPointerType.current = e.pointerType || null
                        }}
                        onClick={(e) => {
                          setSel(r.id)
                          const pt = (e.nativeEvent as PointerEvent).pointerType || rowPointerType.current
                          if (shouldActivateDeskRowOnClick(e.target, coarse, pt)) open(r)
                        }}
                        onFocus={() => setSel(r.id)}
                        onDoubleClick={(e) => {
                          const pt = (e.nativeEvent as PointerEvent).pointerType || rowPointerType.current
                          if (shouldActivateDeskRowOnDoubleClick(coarse, pt)) open(r)
                        }}
                        onContextMenu={(e) => {
                          const b = e.currentTarget.querySelector<HTMLElement>('.desk-col-menu .icon-btn')
                          if (!b) return
                          e.preventDefault()
                          setSel(r.id)
                          b.click()
                        }}
                      >
                        <td>
                          {(() => {
                            const lbl = recordingSessionLabel(r)
                            return (
                              <span className="desk-name">
                                <span className="desk-ellipsis">
                                  {lbl.host}
                                  {lbl.session && <span className="desk-dim"> · {lbl.session}</span>}
                                </span>
                                {admin && <span className="desk-dim desk-sub">{r.owner_name}</span>}
                                {r.truncated && <span className="warn-text desk-sub">{t('rec.truncated')}</span>}
                                {r.gaps && <span className="warn-text desk-sub">{t('rec.gaps')}</span>}
                              </span>
                            )
                          })()}
                        </td>
                        <td className="tnum desk-dim" title={formatDateTime(r.started_at * 1000)}>{clockText(r.started_at)}</td>
                        <td className={'tnum' + (live ? ' rec-len is-live' : ' desk-dim')}>
                          {live ? <><span className="rec-live-dot" aria-hidden="true" />{t('rec.live')}</> : durationText(dur)}
                        </td>
                        <td className="tnum desk-dim">{!live && r.bytes >= 0 ? formatSize(r.bytes) : ''}</td>
                        {admin && (
                          <td className="desk-col-menu" onClick={(e) => e.stopPropagation()} onDoubleClick={(e) => e.stopPropagation()}>
                            <Menu
                              label={r.host_name}
                              button={(o, toggle) => (
                                <button className="icon-btn" tabIndex={-1} aria-label={joinLabel(t('common.more'), r.host_name)} aria-expanded={o} onClick={toggle}>
                                  <MoreHorizontal size={16} />
                                </button>
                              )}
                              items={() => recMenu(r)}
                            />
                          </td>
                        )}
                      </tr>
                    )
                  })}
                </tbody>
              ))}
            </table>
            {more && (
              <div className="desk-more">
                <button className="btn desk-btn" onClick={loadMore} disabled={loadingMore || refreshing}>{loadingMore ? t('common.loading') : t('rec.more')}</button>
              </div>
            )}
          </>
        )}
      </main>
      {dialog}
      </>
    )
  }
  return (
    <>
    <main className="page">
      <div className="page-head">
        <PhoneBack />
        <h1>{t('rec.title')}</h1>
        <div className="spacer" />
        <button type="button" className="icon-btn" onClick={() => load()} disabled={refreshing} aria-label={t('rec.refresh')} title={t('rec.refresh')}>
          <RotateCw size={17} className={refreshing ? 'spin' : undefined} />
        </button>
      </div>
      {list && (
        <p className="lead page-lead">
          {list.enabled ? t('rec.leadOn', { days: list.days }) : t('rec.leadOff')}
          {list.enabled && (admin ? t('rec.leadAdmin') : t('rec.leadMember'))}
        </p>
      )}
      {tools}
      {failed && <LoadError text={list ? t('rec.refreshFailed') : undefined} onRetry={() => load()} />}
      {list === null ? (
        !failed && <p className="loading">{t('common.loading')}</p>
      ) : list.recordings.length === 0 && filtered ? (
        <p className="page-none">
          {t('rec.noMatch')}{' '}
          <button type="button" className="link-btn" onClick={() => narrow(NO_FILTER)}>{t('common.clearFilters')}</button>
        </p>
      ) : list.recordings.length === 0 ? (
        <EmptyState
          icon={<Film size={20} strokeWidth={1.75} />}
          title={t('rec.empty')}
          body={
            list.enabled
              ? t('rec.emptyOnBody')
              : admin
                ? t('rec.emptyOffAdminBody')
                : t('rec.emptyOffMemberBody')
          }
          action={
            list.enabled ? (
              <AppLink className="btn btn-primary" href="/">{t('rec.emptyOpenHosts')}</AppLink>
            ) : admin ? (
              <button type="button" className="btn btn-primary" onClick={() => openSettingsModal('sysconf', 'storage')}>
                {t('rec.emptyOpenSettings')}
              </button>
            ) : undefined
          }
        />
      ) : (
        byDay(list.recordings, (r) => r.started_at).map((g) => (
        <section className="day-group" key={g.key} aria-label={g.heading}>
        <h2 className="day-head">{g.heading}</h2>
        <ul className="rows">
          {g.items.map((r) => {
            const live = r.ended_at === 0
            const dur = (live ? Date.now() / 1000 : r.ended_at) - r.started_at
            const href = '/recordings/' + r.id
            return (
              <li className="row" key={r.id} data-rec={r.id}>
                <AppLink
                  className="row-main no-icon rec-row"
                  href={href}
                  onClick={() => {
                    opened.current = r.id
                    if (kept) kept.opened = r.id
                  }}
                >
                  {/* (Host first; how long — or recording, in red words — a column of its own;
                      the time it began after: 11-05. No icon: every row's was the same.) */}
                  <span className="row-title">{recordingSessionLabel(r).combined}</span>
                  {/* (A length, in words: "13:10:24" reads as a time of day — ux1101 PG-44.) */}
                  <span className={'rec-len tnum' + (live ? ' is-live' : '')}>{live ? <><span className="rec-live-dot" aria-hidden="true" />{t('rec.live')}</> : durationText(dur)}</span>
                  <span className="row-meta tnum" title={formatDateTime(r.started_at * 1000)}>{clockText(r.started_at)}</span>
                  <span className="row-sub">
                    {[admin ? r.owner_name : '', !live && r.bytes >= 0 ? formatSize(r.bytes) : ''].filter(Boolean).join(' · ')}
                    <span className="rec-time-inline">{(admin || (!live && r.bytes >= 0) ? ' · ' : '') + clockText(r.started_at)}</span>
                    {r.truncated && <span className="warn-text">{' · ' + t('rec.truncated')}</span>}
                    {r.gaps && <span className="warn-text">{' · ' + t('rec.gaps')}</span>}
                  </span>
                </AppLink>
                {admin && (
                  <div className="row-actions">
                    <Menu
                      label={r.host_name}
                      button={(open, toggle) => (
                        <button className="icon-btn" aria-label={joinLabel(t('common.more'), r.host_name)} aria-expanded={open} onClick={toggle}>
                          <MoreHorizontal size={18} />
                        </button>
                      )}
                      items={() => recMenu(r)}
                    />
                  </div>
                )}
              </li>
            )
          })}
        </ul>
        </section>
        ))
      )}
      {list && more && (
        <div className="load-more">
          <button className="btn" onClick={loadMore} disabled={loadingMore || refreshing}>{loadingMore ? t('common.loading') : t('rec.more')}</button>
        </div>
      )}
    </main>
    {dialog}
    </>
  )
}

// A parsed recording: output and resizes with their times, in seconds.
type Ev = { t: number; kind: 'o' | 'r' | 'm'; data: string }
type Cast = { width: number; height: number; events: Ev[] }

export function parseCast(text: string): Cast {
  const lines = text.split('\n')
  const head = JSON.parse(lines[0] || '{}')
  const events: Ev[] = []
  for (let i = 1; i < lines.length; i++) {
    if (!lines[i]) continue
    try {
      const [time, kind, data] = JSON.parse(lines[i])
      if (typeof time === 'number' && (kind === 'o' || kind === 'r' || kind === 'm') && typeof data === 'string') events.push({ t: time, kind, data })
    } catch {
      break // a recording cut while it was written ends with a partial line
    }
  }
  return { width: Number(head.width) || 80, height: Number(head.height) || 24, events }
}

// Pauses longer than this play as this long, so idle stretches go by quickly.
const IDLE_CAP = 2

// Times as played: each pause capped at IDLE_CAP when skipping idle time.
function playTimes(events: Ev[], skipIdle: boolean): number[] {
  const out: number[] = []
  let last = 0
  let at = 0
  for (const e of events) {
    const gap = Math.max(0, e.t - last)
    at += skipIdle ? Math.min(gap, IDLE_CAP) : gap
    last = e.t
    out.push(at)
  }
  return out
}

const SPEEDS = [0.5, 1, 2, 4, 8]
const BASE_FONT = 13 // px: the letters' size it is laid out at, scaled down from
const MAX_FONT = 22 // (fitted to a big window: no larger)
const ACTUAL_KEY = 'corral.player.actual'
const WRITE_CHUNK = 64 << 10 // output is fed to the terminal in pieces, each after the last is parsed

// convertPos maps a play position from one time scale to another, keeping
// the same moment of the recording (also between two events).
function convertPos(pos: number, events: Ev[], from: number[], to: number[]): number {
  if (events.length === 0) return 0
  // The same fraction of the way between the events around pos.
  const between = (a0: number, a1: number, b0: number, b1: number) => (a1 > a0 ? b0 + ((pos - a0) / (a1 - a0)) * (b1 - b0) : b0)
  if (pos <= from[0]) return between(0, from[0], 0, to[0])
  let k = 0
  while (k + 1 < from.length && from[k + 1] <= pos) k++
  if (k + 1 >= from.length) return to[to.length - 1]
  return between(from[k], from[k + 1], to[k], to[k + 1])
}

// A terminal fed in order: output is written piece by piece, each piece
// only after the previous one was parsed, and a resize only after the output
// before it, so nothing is laid out at the wrong size.
class Screen {
  term: Terminal
  private chain: Promise<void> = Promise.resolve()
  private dead = false
  constructor(el: HTMLElement, cols: number, rows: number, theme: Terminal['options']['theme'], onResize: () => void) {
    this.term = new Terminal({
      cols, rows, fontFamily: FONT_STACK, fontSize: 13, lineHeight: 1.15, scrollback: 0, disableStdin: true,
      cursorBlink: false, theme, allowProposedApi: true, screenReaderMode: true,
    })
    this.term.loadAddon(new Unicode11Addon())
    this.term.unicode.activeVersion = '11'
    this.term.open(el)
    this.term.onResize(() => requestAnimationFrame(onResize))
  }
  private then(f: () => Promise<void> | void) {
    this.chain = this.chain.then(() => (this.dead ? undefined : f()))
  }
  write(data: string) {
    for (let i = 0; i < data.length; i += WRITE_CHUNK) {
      const part = data.slice(i, i + WRITE_CHUNK)
      this.then(() => new Promise<void>((done) => this.term.write(part, done)))
    }
  }
  resize(cols: number, rows: number) {
    this.then(() => this.term.resize(cols, rows))
  }
  dispose() {
    this.dead = true
    this.term.dispose()
  }
}

export function RecordingPlayerPage({ id }: { id: string }) {
  const touchPlayer = useMedia('(pointer: coarse), (hover: none), (any-pointer: coarse) and (max-width: 759.98px)') || isCoarse()
  const [meta, setMeta] = useState<Recording | null>(null)
  const [cast, setCast] = useState<Cast | null>(null)
  const [error, setError] = useState('')
  const [playing, setPlaying] = useState(false)
  const [pos, setPos] = useState(0) // seconds of play time
  const [speed, setSpeed] = useState(1)
  const [skipIdle, setSkipIdle] = useState(true)
  const [screenGen, setScreenGen] = useState(0) // a new terminal for each start from the beginning
  const hostEl = useRef<HTMLDivElement>(null)
  const fitRef = useRef<HTMLDivElement>(null)
  const screen = useRef<Screen | null>(null)
  const shown = useRef(0) // events given to the terminal so far
  const posRef = useRef(0)
  posRef.current = pos
  usePrefs() // subscribe to preference and system theme changes so paused playback stays in sync
  const scheme = termScheme()

  const toast = useToast()
  const toastRef = useRef(toast)
  toastRef.current = toast
  const castRef = useRef<Cast | null>(null)
  castRef.current = cast
  const againRef = useRef(false)
  const playerCtlRef = useRef<LoadRetryController | null>(null)
  // again: what is shown stays, and play where it stands, if this fails
  // (the newest of one still recorded — pages-1105 2.2).
  const [reloading, setReloading] = useState(false)

  useEffect(() => {
    castRef.current = null
    setMeta(null)
    setCast(null)
    setError('')
    againRef.current = false
    const ctl = createLoadRetryController<[Recording, string]>({
      load: async (signal) => {
        const castReq = (async () => {
          const castCtl = new AbortController()
          let timedOut = false
          const castTimer = setTimeout(() => {
            timedOut = true
            castCtl.abort()
          }, CAST_TIMEOUT_MS)
          const onParentAbort = () => {
            clearTimeout(castTimer)
            castCtl.abort()
          }
          if (signal.aborted) onParentAbort()
          signal.addEventListener('abort', onParentAbort, { once: true })
          try {
            let r: Response
            try {
              r = await fetch('/api/recordings/' + id + '/cast', { credentials: 'same-origin', signal: castCtl.signal })
            } catch {
              if (signal.aborted) throw new ApiError(0, 'aborted', '')
              if (timedOut) throw new ApiError(0, 'network', t('error.network'))
              throw new ApiError(0, 'network', t('error.network'))
            }
            if (!r.ok) {
              throw new ApiError(
                r.status,
                r.status === 429 ? 'rate_limited' : r.status === 404 ? 'not_found' : r.status === 403 ? 'forbidden' : r.status === 401 ? 'unauthorized' : 'internal',
                t('rec.loadFailed'),
                undefined,
                r.headers.get('Retry-After'),
              )
            }
            try {
              return await r.text()
            } catch {
              if (signal.aborted) throw new ApiError(0, 'aborted', '')
              throw new ApiError(0, 'network', t('error.network'))
            }
          } finally {
            clearTimeout(castTimer)
            signal.removeEventListener('abort', onParentAbort)
          }
        })()
        return Promise.all([api<Recording>('GET', '/api/recordings/' + id, undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }), castReq])
      },
      hasData: () => castRef.current !== null,
      isHidden: () => document.hidden,
      selfRetry: false,
      getAuthGen: authGen,
      onStart: () => {
        if (againRef.current) setReloading(true)
      },
      onSettled: () => {
        setReloading(false)
      },
      onSuccess: ([m, text]) => {
        if (!m || typeof m !== 'object' || typeof m.id !== 'string') throw new Error('invalid recording metadata')
        const parsed = parseCast(text)
        castRef.current = parsed
        setMeta(m)
        setCast(parsed)
        setError('')
      },
      onError: ({ error: e }) => {
        const text = e instanceof ApiError && e.status >= 400 && e.message === t('rec.loadFailed') ? t('rec.loadFailed') : errorText(e)
        if (againRef.current) toastRef.current(text, true)
        else setError(text)
      },
    })
    playerCtlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (playerCtlRef.current === ctl) playerCtlRef.current = null
    }
  }, [id])

  const load = (again = false) => {
    againRef.current = again
    const ctl = playerCtlRef.current
    if (!ctl) return
    if (again) {
      ctl.reset()
      ctl.trigger({ force: true })
    } else {
      ctl.retryNow()
    }
  }
  // A full-screen page like the terminal: the document behind does not scroll.
  useEffect(() => holdTermMode(), [])
  useEffect(() => {
    const desktopBar = window.matchMedia('(pointer: fine)').matches
    setChromeColor(desktopBar ? (scheme.dark ? '#15181d' : '#f6f7f9') : (scheme.theme.background ?? null))
    document.documentElement.classList.toggle('term-dark', scheme.dark)
    if (screen.current) screen.current.term.options.theme = scheme.theme
  }, [scheme])

  const times = useMemo(() => (cast ? playTimes(cast.events, skipIdle) : []), [cast, skipIdle])
  // (Its first output's time: at 0 itself a screen is empty — a recording's first output comes a moment after it
  // began — so play is set there before it starts, its first screen drawn — review of ux1101 PG-02.)
  const startAt = useMemo(() => {
    const i = cast ? cast.events.findIndex((e) => e.kind === 'o') : -1
    return i >= 0 ? times[i] : 0
  }, [cast, times])
  const total = times.length ? times[times.length - 1] : 0
  const rawCastTotal = cast && cast.events.length ? cast.events[cast.events.length - 1].t : 0
  const actualTotal = meta && meta.ended_at > meta.started_at ? Math.max(meta.ended_at - meta.started_at, rawCastTotal) : rawCastTotal
  const timeInfo = playerDurationInfo({ pos, total, actualTotal, skipIdle })
  const marker = useMemo(() => {
    const ms = cast?.events.filter((e) => e.kind === 'm') ?? []
    return ms.some((m) => m.data === 'truncated') ? 'truncated' : ms.length > 0 ? 'gaps' : ''
  }, [cast])
  const timesRef = useRef(times)
  timesRef.current = times

  // Fitted to the room there is (pages-1105 2.3): as large as fits both ways,
  // the recorded grid kept — larger by its letters' size (sharp), smaller by
  // scaling the whole down (a terminal recorded on a desktop is wide). Or at
  // its own size, moved about in the room ("actual").
  const [actual, setActual] = useState(() => local.get(ACTUAL_KEY) === '1')
  const actualRef = useRef(actual)
  actualRef.current = actual
  const fitFor = useRef('') // (the room a size was last guessed for)
  const fitTries = useRef(0)
  const refit = () => {
    const el = hostEl.current
    const box = fitRef.current
    const xs = el?.querySelector<HTMLElement>('.xterm-screen')
    const stage = box?.parentElement
    const sc = screen.current
    if (!el || !box || !xs || !stage || !sc) return
    const cs = getComputedStyle(stage)
    const roomW = stage.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight)
    // (Less the lines said under it, and the gaps between.)
    const notes = [...stage.querySelectorAll<HTMLElement>(':scope > .player-note')].reduce((n, x) => n + x.offsetHeight + parseFloat(cs.rowGap || '0'), 0)
    const roomH = stage.clientHeight - parseFloat(cs.paddingTop) - parseFloat(cs.paddingBottom) - notes
    // (Not laid out yet — no width: nothing is measured, nor the room taken
    // as sized; looked at again a frame on, a few times. Taken as sized at
    // nought, it never grew after.)
    if (!xs.offsetWidth || !xs.offsetHeight) {
      if (fitTries.current++ < 10) requestAnimationFrame(refit)
      return
    }
    fitTries.current = 0
    const font = sc.term.options.fontSize ?? BASE_FONT
    // A grid's size does not scale with its letters' exactly (pixels are
    // rounded): a size is guessed once for a room, then only made smaller
    // till it fits — never larger again for the same room, or two sizes
    // would take turns for ever (review cfcc12c).
    const room = `${roomW}x${roomH}x${actualRef.current}`
    const fits = xs.offsetWidth <= roomW + 1 && (roomH <= 40 || xs.offsetHeight <= roomH + 1)
    if (fitFor.current !== room) {
      fitFor.current = room
      // (Its size at the base letters', whatever they are now.)
      const w = (xs.offsetWidth * BASE_FONT) / font
      const h = (xs.offsetHeight * BASE_FONT) / font
      const k = actualRef.current || w <= 0 || h <= 0 ? 1 : Math.min(roomW / w, roomH > 40 ? roomH / h : Infinity)
      const want = k > 1 ? Math.min(MAX_FONT, Math.floor(BASE_FONT * k)) : BASE_FONT
      if (want !== font) {
        sc.term.options.fontSize = want
        requestAnimationFrame(refit) // (measured again once laid out at it)
        return
      }
    } else if (!fits && font > BASE_FONT && !actualRef.current) {
      sc.term.options.fontSize = font - 1
      requestAnimationFrame(refit)
      return
    }
    // (Too big even at the base letters: the whole scaled down to fit.)
    const scale = actualRef.current || xs.offsetWidth <= 0 ? 1 : Math.min(1, roomW / xs.offsetWidth, roomH > 40 ? roomH / xs.offsetHeight : 1)
    el.style.transform = scale < 1 ? `scale(${scale})` : ''
    box.style.width = Math.ceil(xs.offsetWidth * scale) + 'px'
    box.style.height = Math.ceil(xs.offsetHeight * scale) + 'px'
  }
  useEffect(() => {
    local.set(ACTUAL_KEY, actual ? '1' : '0')
    requestAnimationFrame(refit)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [actual])
  useEffect(() => {
    if (!cast || !hostEl.current) return
    // (The recording's own grid resized — a window made narrower while it was
    // recorded: its size guessed anew, larger too. A size of letters set here
    // resizes no grid: no turn taking.)
    const sc = new Screen(hostEl.current, cast.width, cast.height, scheme.theme, () => {
      fitFor.current = ''
      refit()
    })
    screen.current = sc
    fitFor.current = '' // (a new terminal, at the base letters: its size guessed again — review a5cd0ee)
    shown.current = 0
    const stopFontWatch = remeasureTerminalOnFontLoad(
      sc.term,
      FONT_STACK,
      BASE_FONT,
      () => screen.current === sc,
      () => {
        fitFor.current = ''
        refit()
      },
    )
    requestAnimationFrame(refit)
    window.addEventListener('resize', refit)
    return () => {
      stopFontWatch()
      window.removeEventListener('resize', refit)
      sc.dispose()
      if (screen.current === sc) screen.current = null
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cast, screenGen])

  // show brings the terminal to play time `to`: forward by feeding what comes
  // in between; backward by starting a new terminal and feeding from the start.
  const pendingTo = useRef<number | null>(null)
  const show = (to: number) => {
    const sc = screen.current
    const tm = timesRef.current
    if (!cast) return
    if (!sc || (shown.current > 0 && tm[shown.current - 1] > to)) {
      // The old terminal may still be parsing; it is dropped with its queue.
      pendingTo.current = to
      if (sc) {
        screen.current = null
        setScreenGen((g) => g + 1)
      }
      return
    }
    let i = shown.current
    let batch = ''
    for (; i < cast.events.length && tm[i] <= to; i++) {
      const e = cast.events[i]
      if (e.kind === 'o') batch += e.data
      else if (e.kind === 'r') {
        const m = /^(\d+)x(\d+)$/.exec(e.data)
        if (m) {
          if (batch) sc.write(batch)
          batch = ''
          sc.resize(Math.min(1000, Number(m[1])), Math.min(500, Number(m[2])))
        }
      }
    }
    if (batch) sc.write(batch)
    shown.current = i
  }
  // After a new terminal was made for going back, catch it up; a first one
  // is brought to where play stands (the start: what is on the screen at 0
  // seconds is drawn before play — ux1101 PG-02).
  useEffect(() => {
    if (screen.current && pendingTo.current !== null) {
      const to = pendingTo.current
      pendingTo.current = null
      show(to)
    } else if (screen.current && shown.current === 0) {
      const at = posRef.current > 0 ? posRef.current : startAt
      if (at !== posRef.current) setPos(at)
      show(at)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [screenGen, cast])

  // Playback clock: play time runs from where it was at the last play,
  // seek, speed or scale change.
  const clock = useRef({ base: 0, at: 0 })
  useEffect(() => {
    if (!playing) return
    clock.current = { base: posRef.current, at: performance.now() }
    let frame = 0
    const tick = () => {
      const end = timesRef.current.length ? timesRef.current[timesRef.current.length - 1] : 0
      const p = Math.min(end, clock.current.base + ((performance.now() - clock.current.at) / 1000) * speed)
      show(p)
      setPos(p)
      if (p >= end) {
        setPlaying(false)
        return
      }
      frame = requestAnimationFrame(tick)
    }
    frame = requestAnimationFrame(tick)
    return () => cancelAnimationFrame(frame)
    // (A new cast — its newer part read — the clock goes on over it, not the old one: review cfcc12c.)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [playing, speed, skipIdle, cast])

  const seek = (p: number) => {
    show(p)
    setPos(p)
    clock.current = { base: p, at: performance.now() }
  }
  const toggle = () => {
    if (!playing && posRef.current >= total) seek(0)
    setPlaying((v) => !v)
  }
  const toggleRef = useRef(toggle)
  toggleRef.current = toggle
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const tgt = e.target
      if (e.key !== ' ' || tgt instanceof HTMLInputElement || tgt instanceof HTMLSelectElement || tgt instanceof HTMLButtonElement || tgt instanceof HTMLAnchorElement) return
      e.preventDefault()
      if (!e.repeat) toggleRef.current()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  // Recorded still: as far as was read, and the rest read on asking. Play
  // stops (a running clock would carry on over the old recording) and goes
  // on from the same moment: the part read before plays at the same times.
  const live = !!meta && meta.ended_at === 0 && marker !== 'truncated'
  const readUntil = meta && cast && cast.events.length ? new Date((meta.started_at + cast.events[cast.events.length - 1].t) * 1000) : null
  const loadNewer = () => {
    setPlaying(false)
    load(true)
  }

  const changeScale = (next: boolean) => {
    if (!cast) return
    const p = convertPos(posRef.current, cast.events, times, playTimes(cast.events, next))
    setSkipIdle(next)
    setPos(p)
    clock.current = { base: p, at: performance.now() }
  }
  // On the new scale the screen is brought to the converted position (the
  // same moment; this only matters at the edges of rounding).
  useEffect(() => {
    if (!playing) show(posRef.current)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [skipIdle])

  return (
    <div className={'term-root player-root ' + (scheme.dark ? 'dark' : 'light')} style={chromeVars(scheme) as React.CSSProperties}>
      <header className="term-bar">
        <button className="icon-btn" onClick={() => navigate('/recordings')} aria-label={t('common.back')} title={t('common.back')}>
          <ChevronLeft size={20} />
        </button>
        <div className="player-title">
          <span className="term-host-name">{meta ? recordingSessionLabel(meta).combined : ''}</span>
          {meta && (
            <span className="term-status">
              {meta.owner_name} · {formatDateTime(meta.started_at * 1000)}
              {live && readUntil ? ' · ' + t('rec.liveUntil', { time: formatTimeOfDay(readUntil) }) : marker === 'truncated' ? ' · ' + t('rec.truncated') : meta.ended_at === 0 ? ' · ' + t('rec.live') : ''}
            </span>
          )}
        </div>
        <div className="spacer" />
        {live && (
          <button type="button" className="btn btn-ghost player-newer" onClick={loadNewer} disabled={reloading}>
            <RotateCw size={15} className={reloading ? 'spin' : undefined} /> {t('rec.loadNewer')}
          </button>
        )}
        <a className="icon-btn" href={`/api/recordings/${id}/cast?download=1`} aria-label={t('rec.download')} title={t('rec.download')}>
          <Download size={19} />
        </a>
      </header>
      <div className={'player-stage' + (actual ? ' is-actual' : '')}>
        {error ? (
          <LoadError text={error} onRetry={() => load()} />
        ) : !cast ? (
          <p className="hint">{t('common.loading')}</p>
        ) : (
          <div className="player-fit" ref={fitRef}>
            <div className="player-screen" ref={hostEl} key={screenGen} onClick={toggle} />
          </div>
        )}
        {/* (Not begun: a play button over the screen, the way to start said under it — 11-05.) */}
        {cast && !playing && pos <= startAt && (
          <div className="player-start">
            <button type="button" className="player-start-btn" onClick={toggle} aria-label={t('rec.play')}>
              <Play size={26} />
            </button>
            <p className="player-note">{t(touchPlayer ? 'rec.startHintTouch' : 'rec.startHint')}</p>
          </div>
        )}
        {marker && <p className="hint player-note">{marker === 'truncated' ? t('rec.truncatedNote') : t('rec.gapsNote')}</p>}
      </div>
      <div className="player-controls">
        <button className="icon-btn player-play" onClick={toggle} disabled={!cast} aria-label={playing ? t('rec.pause') : t('rec.play')} title={(playing ? t('rec.pause') : t('rec.play')) + ' (Space)'}>
          {playing ? <Pause size={20} /> : <Play size={20} />}
        </button>
        <span className="tnum player-time">
          <span>{timeInfo.posText} / {timeInfo.totalText}</span>
          {timeInfo.compressed && (
            <span className="player-time-actual">
              {t('rec.compressedDuration', { actual: timeInfo.actualText, compressed: timeInfo.totalText })}
            </span>
          )}
        </span>
        <input
          className="player-seek"
          type="range"
          min={0}
          max={Math.max(total, 0.001)}
          step="any" // any position: a step would keep the slider off the very end
          value={pos}
          disabled={!cast}
          aria-label={t('rec.position')}
          aria-valuetext={formatDuration(pos)}
          onChange={(e) => seek(Number(e.target.value))}
        />
        <select className="player-speed" value={speed} onChange={(e) => setSpeed(Number(e.target.value))} aria-label={t('rec.speed')}>
          {SPEEDS.map((s) => <option key={s} value={s}>{s}×</option>)}
        </select>
        <button type="button" className="icon-btn player-size" aria-pressed={actual} onClick={() => setActual(!actual)} aria-label={t('rec.actualSize')} title={t(actual ? 'rec.fitSize' : 'rec.actualSize')}>
          <Maximize2 size={17} />
        </button>
        <label className="player-idle">
          <input type="checkbox" checked={skipIdle} onChange={(e) => changeScale(e.target.checked)} />
          {t('rec.skipIdle')}
        </label>
      </div>
    </div>
  )
}
