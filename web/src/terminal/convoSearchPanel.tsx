import { useEffect, useRef, useState } from 'react'
import { ChevronDown, ChevronUp } from 'lucide-react'
import { t } from '../i18n'
import type { Item } from './convoItems'
import { itemKey, search, type Hit } from './convoSearch'
import { ConvoOverlayPanel } from './convoOverlayPanel'

// The conversation searched (what is read in): its hits as excerpts, gone
// to one by one (Enter, ↓; Shift+Enter, ↑) or by a tap; the part before read
// in on asking, a batch at a time, and searched again.

const FIELD: Record<Hit['field'], string> = {
  user: 'convoSearch.user',
  answer: 'convoSearch.answer',
  text: 'convoSearch.text',
  thinking: 'convoSearch.thinking',
  tool: 'convoSearch.tool',
  output: 'convoSearch.output',
  summary: 'convoSearch.summary',
  note: 'convoSearch.note',
}

export function ConvoSearchPanel({
  list,
  of,
  onGo,
  older,
  onOlder,
  onClose,
  returnFocus,
}: {
  list: Item[]
  of: string
  onGo: (hit: Hit, gone: () => void) => boolean
  older?: { can: boolean; busy: boolean }
  onOlder: () => void
  onClose: () => void
  returnFocus?: () => HTMLElement | null
}) {
  const [q, setQ] = useState('')
  const [hits, setHits] = useState<Hit[] | null>(null)
  const [capped, setCapped] = useState(false)
  const [at, setAt] = useState(-1)
  const [gone, setGone] = useState(false)
  const input = useRef<HTMLInputElement>(null)
  const listNow = useRef(list)
  listNow.current = list
  // When it is searched: 250 ms after the last key, another log in front,
  // or the part before read in (the first item another); as what is read
  // in changes otherwise, at most every 2 s, a search under way let finish
  // (not on every word the agent writes, nor put off while it writes on).
  const first = list.length ? itemKey(list[0]) : ''
  const sched = useRef({ query: '', of: null as string | null, timer: 0, stop: () => {}, running: false, cut: false, dirty: false, at: 0 }) // (of: the log last searched; cut: a search stopped before its end)
  const runNow = () => {
    const s = sched.current
    s.timer = 0
    s.running = true
    s.cut = false
    s.dirty = false
    s.at = Date.now()
    s.stop = search(listNow.current, s.query, (h, more) => {
      s.running = false
      setHits(h)
      setCapped(more)
      setAt((a) => (a >= h.length ? -1 : a))
      if (s.dirty) later()
    })
  }
  const later = (soon = false) => {
    const s = sched.current
    if (s.timer || s.running || !s.query) return
    s.timer = window.setTimeout(runNow, soon ? 250 : Math.max(250, s.at + 2000 - Date.now()))
  }
  useEffect(() => {
    const s = sched.current
    clearTimeout(s.timer)
    s.timer = 0
    s.stop()
    s.running = false
    const changed = s.query !== q.trim() || s.of !== of
    s.query = q.trim()
    s.of = of
    // (Of another search, or another log: not to be gone to. The same, shown again from a tab behind: where it was
    // kept, the search run again only if it was cut short.)
    if (changed) {
      setHits(null)
      setAt(-1)
    }
    if (s.query && (changed || s.dirty || s.cut)) s.timer = window.setTimeout(runNow, 250)
    return () => {
      clearTimeout(s.timer)
      if (s.running || s.timer) s.cut = true
      s.timer = 0
      s.stop()
      s.running = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [q, of])
  // (The first item another, the part before read in (or the oldest let
  // go): soon, but a search under way let finish, nothing put off.)
  useEffect(() => {
    sched.current.dirty = true
    later(true)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [first])
  useEffect(() => {
    sched.current.dirty = true
    later()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [list])
  const go = (i: number, closeAfter = false) => {
    if (!hits?.length) return
    const n = (i + hits.length) % hits.length
    setAt(n)
    const ok = onGo(hits[n], () => setGone(true))
    setGone(!ok)
    if (ok && closeAfter) onClose()
  }
  // (Kept in view in the list: the one gone to.)
  const listBox = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (at >= 0) listBox.current?.querySelectorAll('.convo-search-hit')[at]?.scrollIntoView({ block: 'nearest' })
  }, [at])
  const count = hits?.reduce((n, h) => n + h.count, 0) ?? 0
  return (
    <ConvoOverlayPanel
      title={t('convoSearch.item')}
      className="convo-search"
      initialFocusRef={input}
      returnFocus={returnFocus}
      onClose={onClose}
    >
      <div className="convo-search-bar" role="search">
        <input
          ref={input}
          className="convo-search-input"
          type="search"
          placeholder={t('convoSearch.placeholder')}
          aria-label={t('convoSearch.placeholder')}
          value={q}
          onChange={(e) => setQ(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' || e.key === 'ArrowDown' || e.key === 'ArrowUp') {
              if (e.nativeEvent.isComposing || e.keyCode === 229) return
              e.preventDefault()
              go(at < 0 ? (e.shiftKey || e.key === 'ArrowUp' ? -1 : 0) : at + (e.shiftKey || e.key === 'ArrowUp' ? -1 : 1))
            }
          }}
        />
        <span className="convo-search-count" aria-live="polite">
          {q.trim() && hits ? (hits.length ? (at >= 0 ? `${at + 1}/${hits.length} · ` : '') + t('convoSearch.count', { n: count }) : t('convoSearch.none')) : ''}
        </span>
        <button type="button" className="icon-btn convo-search-nav" disabled={!hits?.length} aria-label={t('convoSearch.prev')} title={t('convoSearch.prev')} onClick={() => go(at < 0 ? -1 : at - 1)}>
          <ChevronUp size={16} />
        </button>
        <button type="button" className="icon-btn convo-search-nav" disabled={!hits?.length} aria-label={t('convoSearch.next')} title={t('convoSearch.next')} onClick={() => go(at + 1)}>
          <ChevronDown size={16} />
        </button>
      </div>
      {!!hits?.length && (
        <div className="convo-search-hits" ref={listBox}>
          {hits.map((h, i) => (
            <button key={h.key + ':' + h.field + (h.stepKey ? ':' + h.stepKey : '')} type="button" className={'convo-search-hit' + (i === at ? ' is-at' : '')} aria-current={i === at || undefined} onClick={() => go(i, true)}>
              <span className="convo-search-field">
                {t(FIELD[h.field] as Parameters<typeof t>[0])}
                {h.count > 1 ? ' ×' + h.count : ''}
              </span>
              <span className="convo-search-text">
                {h.before}
                <mark>{h.match}</mark>
                {h.after}
              </span>
            </button>
          ))}
        </div>
      )}
      {(capped || gone || older?.can) && (
        <div className="convo-search-foot">
          {capped && <span>{t('convoSearch.capped')}</span>}
          {gone && <span>{t('convoSearch.gone')}</span>}
          {older?.can && (
            <button type="button" className="btn btn-ghost" disabled={older.busy} onClick={onOlder}>
              {older.busy ? t('convoSearch.reading') : t('convoSearch.older')}
            </button>
          )}
        </div>
      )}
    </ConvoOverlayPanel>
  )
}
