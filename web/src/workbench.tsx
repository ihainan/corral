import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Bot, Command, Film, Gauge, Inbox, LogOut, Server, Settings, SquareSlash, SquareTerminal } from 'lucide-react'
import { openPalette, PALETTE_ARIA_KEY, PALETTE_IS_MAC, PALETTE_KEY } from './palette'
import { signOut, useSession } from './app'
import { joinClause, t } from './i18n'
import { navigate, usePath } from './router'
import { AppLink } from './components/AppLink'
import { isPlainPrimaryClick } from './linkPolicy'
import { countedAgents, hasSameWsParent, latestSessions, listAgents, rowTitle, useWaitingCount } from './terminal/agents'
import { useGlobalInboxBadge } from './terminal/inboxStore'
import { buildAgentAddress } from './terminal/sessionName'
import { dedupeRowSubtitle } from './terminal/tmuxRow'
import { AgentIcon } from './terminal/agentIcons'
import { MenuLayer, useToast, type MenuItem } from './components/ui'
import { Avatar } from './components/Avatar'
import { getPrefs, usePrefs } from './prefs'
import { primaryNavHref } from './routePolicy'
import { modalShown } from './shown'
import { onMac, railKeyName, RAIL_KEYS, takenFromTerminal } from './terminal/pageKeys'
import { decideRailKey, RAIL_HOLD_MS, railHoldTransition } from './terminal/railKeys'

// A field one types in: not a terminal's (its own textarea: the terminal's keys are terminalHasKeys').
const typedIn = (t: EventTarget | null) =>
  t instanceof HTMLElement && !t.classList.contains('xterm-helper-textarea') && (t.isContentEditable || t.tagName === 'TEXTAREA' || (t.tagName === 'INPUT' && !['checkbox', 'radio', 'button', 'submit', 'range', 'color', 'file'].includes((t as HTMLInputElement).type)))
const inTerminal = (t: EventTarget | null) => t instanceof Element && !!t.closest('.xterm')
const isRailVisible = (nav: HTMLElement | null) =>
  !!nav && nav.getClientRects().length > 0 && !nav.closest('.inactive, [inert]') && getComputedStyle(nav).visibility !== 'hidden'
import { isDesktopSettings, openSettingsModal } from './pages/settingsModal'

// The workbench: one frame round every page on a desktop or tablet (760 and
// up) — an icon rail on the left (where to go), a status bar along the
// bottom (what the window is at), the page between. Phones keep their tab bar
// (workbench design 11-23). Each page draws the rail and the bar in its own
// colours: a terminal's scheme reaches them through --wb-* (terminal.css).

const WB_QUERY = '(min-width: 760px)'
function useMedia(query: string): boolean {
  const [m, setM] = useState(() => window.matchMedia(query).matches)
  useEffect(() => {
    const mq = window.matchMedia(query)
    const on = () => setM(mq.matches)
    on() // (shown again from a tab behind: the width may have changed meanwhile)
    mq.addEventListener('change', on)
    return () => mq.removeEventListener('change', on)
  }, [query])
  return m
}
export const useWorkbench = (): boolean => useMedia(WB_QUERY)
// The pages laid out as a desktop app's (UI 12, 11-25): a toolbar, content from the left, tables — 900 wide and up,
// a tablet turned too; a phone's and an upright tablet's as they were. (app.css: the same width, .page-desk.)
const DESK_QUERY = '(min-width: 900px)'
export const useDeskPages = (): boolean => useMedia(DESK_QUERY)
const COARSE_QUERY = '(pointer: coarse)'
export const useCoarse = (): boolean => useMedia(COARSE_QUERY)
// Matches prefs.ts phone check: touch-first narrow screens (tablets stay false).
export const PHONE_QUERY = '(pointer: coarse) and (max-width: 599px)'
export const usePhoneScreen = (): boolean => useMedia(PHONE_QUERY)

export type RailKey = 'agents' | 'inbox' | 'terminals' | 'hosts' | 'keys' | 'settings' | 'recordings'

// Focus-visible skip link placed before the sidebar/rail so keyboard and screen
// reader users can jump past navigation straight into the main content area.
export function SkipToMain({ targetId = 'main-content' }: { targetId?: string }) {
  return (
    <a
      href={`#${targetId}`}
      className="skip-link"
      onClick={(e) => {
        e.preventDefault()
        const host = document.getElementById(targetId)
        if (!host) return
        const main = host.querySelector<HTMLElement>('main')
        const target = main ?? host
        if (!target.hasAttribute('tabindex')) target.setAttribute('tabindex', '-1')
        target.focus()
      }}
    >
      {t('nav.skipToMain')}
    </a>
  )
}

export function Rail({ active, shown = true }: { active?: RailKey; shown?: boolean }) {
  const { me, setMe, boot } = useSession()
  const toast = useToast()
  const path = usePath()
  const prefs = usePrefs()
  // Global badge for Inbox (works on /hosts, /t, /agents, /inbox even before /agents mounts).
  const inboxBadge = useGlobalInboxBadge(Boolean(me), false)
  const [account, setAccount] = useState<DOMRect | null>(null)
  const meBtn = useRef<HTMLButtonElement>(null) // (this rail's: another page's, hidden, has one too)
  const navRef = useRef<HTMLElement>(null)
  // Alt (⌥) held a moment, nothing else with it: each page's number and name beside its icon, and Alt+n then goes
  // there even from a terminal that has the keys first — held, it is plainly the rail that is asked (doc UI 28:
  // ⌥1 went to herdr, which has the same keys, and nothing said why). Let go, gone. A quick Alt+n is as before.
  const [held, setHeld] = useState(false)
  const heldRef = useRef(false)
  const shownRef = useRef(shown)
  shownRef.current = shown
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    const cancelTimer = () => {
      if (timer !== undefined) {
        clearTimeout(timer)
        timer = undefined
      }
    }
    const drop = () => {
      cancelTimer()
      if (heldRef.current) {
        heldRef.current = false
        setHeld(false)
      }
    }
    const contextFor = (target: EventTarget | null) => ({
      railActive: shownRef.current && isRailVisible(navRef.current),
      modalOpen: modalShown(),
      mac: onMac(),
      inTextField: typedIn(target),
      inTerminal: inTerminal(target),
      keysFirst: getPrefs().keysFirst,
    })
    const onKeyDown = (e: KeyboardEvent) => {
      const ctx = contextFor(e.target)
      const holdAct = railHoldTransition('keydown', e, { pending: timer !== undefined, shown: heldRef.current }, ctx)
      if (holdAct === 'start-timer') {
        timer = setTimeout(() => {
          timer = undefined
          if (!shownRef.current || !isRailVisible(navRef.current) || modalShown()) return
          heldRef.current = true
          setHeld(true)
        }, RAIL_HOLD_MS)
        return
      }
      if (holdAct === 'cancel') cancelTimer()
      else if (holdAct === 'hide') drop()

      const nav = navRef.current
      if (!nav) return
      const links = nav.querySelectorAll<HTMLAnchorElement>('a[data-rail-key]')
      let currentIndex = -1
      links.forEach((a, idx) => {
        if (a.getAttribute('aria-current') === 'page') currentIndex = idx
      })
      const decision = decideRailKey(e, {
        ...ctx,
        hintsShown: heldRef.current,
        itemCount: links.length,
        currentIndex,
      })
      if (decision.action === 'ignore') return
      const to = links[decision.index]
      if (!to) return
      e.preventDefault()
      e.stopPropagation()
      if (decision.hideHints) drop()
      if (decision.action === 'navigate') {
        if (decision.notifyTakenFromTerminal) takenFromTerminal(e, RAIL_KEYS, (m) => toast(m), (key) => t('keys.taken', { key }))
        to.click()
      }
    }
    const onKeyUp = (e: KeyboardEvent) => {
      const act = railHoldTransition('keyup', e, { pending: timer !== undefined, shown: heldRef.current }, contextFor(e.target))
      if (act === 'hide') drop()
    }
    const onFocusIn = (e: FocusEvent) => {
      const act = railHoldTransition('focus-text', null, { pending: timer !== undefined, shown: heldRef.current }, contextFor(e.target))
      if (act === 'hide') drop()
    }
    const onVisibility = () => {
      if (document.hidden) drop()
    }
    if (!shown) {
      drop()
      return
    }
    window.addEventListener('keydown', onKeyDown, true)
    window.addEventListener('keyup', onKeyUp, true)
    window.addEventListener('blur', drop)
    document.addEventListener('focusin', onFocusIn, true)
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      drop()
      window.removeEventListener('keydown', onKeyDown, true)
      window.removeEventListener('keyup', onKeyUp, true)
      window.removeEventListener('blur', drop)
      document.removeEventListener('focusin', onFocusIn, true)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [shown, toast])
  const items: { key: RailKey; href: string; label: string; icon: ReactNode }[] = [
    { key: 'agents', href: primaryNavHref('agents', prefs.defaultHome), label: t('nav.agents'), icon: <Bot size={19} strokeWidth={1.75} /> },
    { key: 'inbox', href: '/inbox', label: t('nav.inbox'), icon: <Inbox size={19} strokeWidth={1.75} /> },
    // (The terminals' page, apart from the agents' since 11-24: the terminal last in front there.)
    { key: 'terminals', href: '/t', label: t('nav.terminals'), icon: <SquareTerminal size={19} strokeWidth={1.75} /> },
    { key: 'hosts', href: '/hosts', label: t('nav.hosts'), icon: <Server size={19} strokeWidth={1.75} /> },
    ...(boot.recordings ? [{ key: 'recordings' as const, href: '/recordings', label: t('nav.recordings'), icon: <Film size={19} strokeWidth={1.75} /> }] : []),
  ]
  const n = inboxBadge.total
  const name = me?.display_name || me?.username || ''
  const isAdminPath = path === '/admin' || path.startsWith('/admin/')
  const settingsActive = active === 'settings' || isAdminPath
  return (
    <nav className={'wb-rail' + (held ? ' is-keys' : '')} ref={navRef} aria-label={t('nav.main')}>
      <div className="wb-rail-top">
        <button
          type="button"
          className="wb-rail-item"
          onClick={openPalette}
          aria-label={t('palette.title')}
          title={`${t('palette.title')} (${PALETTE_KEY})`}
          aria-keyshortcuts={PALETTE_ARIA_KEY}
        >
          {PALETTE_IS_MAC ? <Command size={19} strokeWidth={1.75} aria-hidden="true" /> : <SquareSlash size={19} strokeWidth={1.75} aria-hidden="true" />}
        </button>
      </div>
      {items.map((i, at) => (
        <AppLink
          key={i.key}
          className="wb-rail-item"
          href={i.href}
          aria-current={i.key === active ? 'page' : undefined}
          data-rail-key
          title={at < 9 ? `${i.label} (${railKeyName(at + 1)})` : i.label}
          aria-keyshortcuts={at < 9 ? `Alt+${at + 1}` : undefined}
          aria-label={i.key === 'inbox' && n > 0 ? joinClause(i.label, t(inboxBadge.stale ? 'nav.waitingStaleN' : 'nav.inboxPendingN', { n })) : i.label}
        >
          {i.icon}
          {held && at < 9 && (
            <span className="wb-rail-hint" aria-hidden="true">
              <kbd>{at + 1}</kbd>
              {i.label}
            </span>
          )}
          {i.key === 'inbox' && n > 0 && (
            <span
              className={
                'wb-rail-badge' +
                (inboxBadge.hasUrgentAsks ? ' is-urgent' : ' is-neutral') +
                (inboxBadge.stale ? ' is-stale' : '')
              }
              aria-hidden="true"
            >
              {n > 99 ? '99+' : n}
            </span>
          )}
        </AppLink>
      ))}
      <span className="wb-rail-gap" />
      <AppLink
        className="wb-rail-item"
        href="/settings"
        aria-current={settingsActive ? 'page' : undefined}
        title={t('nav.settings') + ' (' + (/Mac|iPhone|iPad/.test(navigator.platform) ? '⌘,' : 'Ctrl+,') + ')'}
        aria-label={t('nav.settings')}
        onClick={(e) => {
          if (isPlainPrimaryClick(e) && isDesktopSettings() && path !== '/settings' && !path.startsWith('/settings/')) {
            e.preventDefault()
            openSettingsModal(active === 'agents' ? 'chat' : isAdminPath ? 'sysconf' : undefined) // (from the conversations: their own part; from admin pages: Administration)
          }
        }}
      >
        <Settings size={19} strokeWidth={1.75} />
      </AppLink>
      <button
        type="button"
        ref={meBtn}
        className="wb-rail-item wb-rail-me"
        aria-label={t('wb.account', { name })}
        title={name}
        aria-haspopup="menu"
        aria-expanded={!!account}
        onClick={(e) => setAccount(e.currentTarget.getBoundingClientRect())}
      >
        <Avatar id={me?.id} at={me?.avatar_at} name={name} className="wb-rail-avatar" />
      </button>
      {account && (
        <MenuLayer
          label={t('wb.account', { name })}
          note={name} // (the popover shows no heading: who is signed in, said above the act)
          // (From its bottom corner: at the rail's foot the menu goes up, so its foot meets the avatar's, beside
          // it — not over the settings button above, as it did from the top. Doc UI item 5, 11-24.)
          anchor={new DOMRect(account.right + 4, account.bottom, 0, 0)}
          at="point"
          sheet={false}
          trigger={() => meBtn.current}
          items={[
            { label: t('nav.subscriptions'), icon: <Gauge size={16} />, onSelect: () => openSettingsModal('subscriptions') },
            { label: t('nav.signOut'), icon: <LogOut size={16} />, separator: true, onSelect: () => void signOut(setMe, toast) },
          ]}
          onClose={() => setAccount(null)}
        />
      )}
    </nav>
  )
}

// The status bar: on its left what the page in front is at (its connection,
// branch, permission mode — the page gives it), on its right how many agents
// wait for the person and work, across every session.
export function StatusBar({ children, right }: { children?: ReactNode; right?: ReactNode }) {
  const onInboxPage = typeof window !== 'undefined' && window.location?.pathname === '/inbox'
  const counts = useWaitingCount(false)
  const inboxBadge = useGlobalInboxBadge(true, false)
  const parts: string[] = []
  if (counts.n) parts.push(t('wb.waitingN', { n: counts.n }))
  if (!onInboxPage && inboxBadge.pendingDeliveries > 0) parts.push(t('wb.pendingDeliveriesN', { n: inboxBadge.pendingDeliveries }))
  if (counts.working) parts.push(t('wb.workingN', { n: counts.working }))
  // (Pressed: which they are — those waiting, then at work —, each to go to. As
  // they were as it opened: redrawn by each read, it moved the focus back to its
  // first, or kept those of before — review of 11-23.)
  const [list, setList] = useState<{ at: DOMRect; items: MenuItem[]; note: string } | null>(null)
  const btn = useRef<HTMLButtonElement>(null)
  const leftRef = useRef<HTMLDivElement>(null)
  const trigger = useCallback(() => btn.current, [])
  const close = useCallback(() => setList(null), [])

  // Mark every visible left-side status item after the first with data-wb-sep
  // so 1px vertical dividers appear strictly between visible items (never before
  // the first, never after the last, and never stranded when portals or optional
  // items mount/unmount or hide). Observers mount once and coalesce subsequent
  // mutations/resizes into a single animation frame instead of re-binding and
  // forcing synchronous reflow on every parent re-render.
  useLayoutEffect(() => {
    const left = leftRef.current
    if (!left) return
    let raf = 0
    const sync = () => {
      raf = 0
      const nodes = [...left.querySelectorAll<HTMLElement>('.wb-status-item, .convo-runs.in-status > .convo-runs-item')]
      const barShown = left.getClientRects().length > 0
      let seen = false
      for (const el of nodes) {
        const cs = getComputedStyle(el)
        const visible = cs.display !== 'none' && cs.visibility !== 'hidden' && !el.hidden && (!barShown || el.getClientRects().length > 0)
        if (visible && seen) {
          if (!el.hasAttribute('data-wb-sep')) el.setAttribute('data-wb-sep', '')
        } else {
          if (el.hasAttribute('data-wb-sep')) el.removeAttribute('data-wb-sep')
        }
        if (visible) seen = true
      }
    }
    const syncNow = () => {
      if (raf && typeof cancelAnimationFrame === 'function') cancelAnimationFrame(raf)
      sync()
    }
    const scheduleSync = () => {
      if (raf) return
      if (typeof requestAnimationFrame === 'function') {
        raf = requestAnimationFrame(sync)
      } else {
        sync()
      }
    }
    sync()
    // MutationObserver runs in a microtask right after React commits DOM changes
    // (before paint), so running syncNow() eliminates 1-frame divider flashes.
    // attributeFilter ignores data-wb-sep, preventing self-triggered loops.
    const mo = new MutationObserver(syncNow)
    mo.observe(left, { childList: true, subtree: true, attributes: true, attributeFilter: ['class', 'style', 'hidden'] })
    const ro = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(scheduleSync) : null
    ro?.observe(left)
    return () => {
      if (raf && typeof cancelAnimationFrame === 'function') cancelAnimationFrame(raf)
      mo.disconnect()
      ro?.disconnect()
    }
  }, [])
  const items = (): MenuItem[] => {
    const { waiting, working } = countedAgents()
    const allLiveRows = latestSessions() ? listAgents(latestSessions()!).rows : [...waiting, ...working]
    const item = (r: (typeof waiting)[number], i: number, first: boolean): MenuItem => {
      const title = rowTitle(r, { sameWsParent: hasSameWsParent(r, allLiveRows) })
      const host = dedupeRowSubtitle(title, [r.s.host_name])
      return {
        label: host ? `${title} · ${host}` : title,
        icon: <AgentIcon program={r.a.agent} size={16} bare />,
        separator: first && i === 0,
        onSelect: () => navigate(buildAgentAddress({ s: r.s.id, pane: r.a.pane_id, session: r.s })),
      }
    }
    const inboxEntry: MenuItem = {
      label: inboxBadge.total > 0 ? t('wb.openInboxN', { n: inboxBadge.total }) : t('wb.openInbox'),
      icon: <Inbox size={16} />,
      onSelect: () => navigate('/inbox'),
    }
    const liveItems = [
      ...waiting.map((r, i) => item(r, i, true)),
      ...working.map((r, i) => item(r, i, waiting.length === 0 ? true : waiting.length > 0)),
    ]
    return [inboxEntry, ...liveItems]
  }
  return (
    <footer className="wb-status" aria-label={t('wb.status')}>
      <div className="wb-status-left" ref={leftRef}>{children}</div>
      <span className="wb-status-gap" />
      {right && <div className="wb-status-right">{right}</div>}
      {parts.length > 0 && (
        <button
          type="button"
          ref={btn}
          className={'wb-status-counts wb-status-item is-btn' + (counts.stale ? ' is-stale' : '')}
          title={counts.stale ? t('nav.waitingStale') : t('wb.countsList')}
          aria-haspopup="menu"
          aria-expanded={!!list}
          onClick={(e) => setList({ at: e.currentTarget.getBoundingClientRect(), items: items(), note: parts.join(' · ') })}
        >
          {parts.join(' · ')}
        </button>
      )}
      {list && <CountsMenu at={list.at} items={list.items} note={list.note} trigger={trigger} onClose={close} />}
    </footer>
  )
}

// One item of the status bar's left: a mark, words, a title saying more.
export function StatusItem({ children, title, ariaLabel, mark, onClick, tone, className }: { children: ReactNode; title?: string; ariaLabel?: string; mark?: 'on' | 'off' | 'trouble'; onClick?: () => void; tone?: 'danger' | 'warn'; className?: string }) {
  const cls = 'wb-status-item' + (tone ? ' is-' + tone : '') + (className ? ' ' + className : '')
  const body = (
    <>
      {mark && <span className={'wb-status-mark is-' + mark} aria-hidden="true" />}
      {children}
    </>
  )
  return onClick ? (
    <button type="button" className={cls + ' is-btn'} title={title} aria-label={ariaLabel} onClick={onClick}>
      {body}
    </button>
  ) : (
    <span className={cls} title={title} aria-label={ariaLabel}>
      {body}
    </span>
  )
}

// (Its anchor made once: a new one each draw would open it again.)
const CountsMenu = memo(function CountsMenu({ at, items, note, trigger, onClose }: { at: DOMRect; items: MenuItem[]; note: string; trigger: () => HTMLElement | null; onClose: () => void }) {
  const anchor = useMemo(() => new DOMRect(at.right, at.top - 4, 0, 0), [at])
  return <MenuLayer label={t('wb.countsList')} note={note} anchor={anchor} at="point" sheet={false} trigger={trigger} items={items} onClose={onClose} />
})

// Where a key in a desktop table's body was pressed (UI 12): on a row, or on a row's ⋯ (focus is left there when its
// menu is closed with Escape) — there the arrows still move the row chosen, Return and Escape are the button's. A key in
// the menu itself (portalled out of the cell, though its events reach the table through React) is neither.
export function deskRowKey(e: { target: EventTarget }): 'row' | 'menu' | null {
  const el = e.target as HTMLElement
  if (el.tagName === 'TR') return 'row'
  return el.closest?.('td.desk-col-menu') ? 'menu' : null
}

// Decide whether this specific interaction is touch/pen input. Prefer the
// event's pointerType so a tablet with an attached mouse/trackpad keeps mouse
// semantics (single-click selects, double-click opens); fall back to coarse
// media matching only when pointerType is unavailable.
export function isTouchPointerType(pointerType: string | null | undefined, coarseFallback: boolean): boolean {
  if (pointerType === 'touch' || pointerType === 'pen') return true
  if (pointerType === 'mouse') return false
  return coarseFallback
}

// On touch/pen input, a single tap on a desktop table row performs the same
// open/connect action as a double-click on mouse devices. Clicks inside the
// trailing menu cell, portalled menu items, or any nested button/link/control
// must not trigger the row action.
export function shouldActivateDeskRowOnClick(
  target: EventTarget | null,
  coarse: boolean,
  pointerType?: string | null,
): boolean {
  if (!isTouchPointerType(pointerType, coarse)) return false
  const el = target as { closest?: (sel: string) => unknown } | null
  if (el?.closest?.('.desk-col-menu, [role="menu"], [role="menuitem"], button, a, input, select, textarea, label')) return false
  return true
}

export function shouldActivateDeskRowOnDoubleClick(coarse: boolean, pointerType?: string | null): boolean {
  return !isTouchPointerType(pointerType, coarse)
}
