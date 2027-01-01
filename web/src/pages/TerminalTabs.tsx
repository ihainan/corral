import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { modalShown } from '../shown'
import { ArrowLeftToLine, ArrowRightToLine, Bot, ChevronLeft, ChevronRight, CircleHelp, ExternalLink, Link2, Plus, Power, Server, SquareTerminal, TextCursorInput, TriangleAlert, X } from 'lucide-react'
import { AgentsChat } from './AgentsChat'
import { AgentsChatGate } from './agentTabs'
import { useSession } from '../app'
import { api, authGen, choiceOf, errorText, isActiveSessionState, onAuthChange, probeBootstrap, type DiscoveredShell, type Host, type OpenChoice, type SessionInfo } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController } from '../loadRetry'
import { canEndRemoteSession, endRemoteSessionKeys, sessionClosePolicy } from '../terminal/endSessionPolicy'
import { batchClosePolicy, nextRouteAfterBatchClose, nextRouteAfterClosingTab, partitionBatchCloseResults, type BatchCloseFailure } from '../terminal/tabClosePolicy'
import { EndSessionConfirm } from '../terminal/EndSessionConfirm'
import { sessionMuxKind, sessionOptionLabel, sessionWhich } from '../terminal/sessionName'
import { MuxIcon } from '../terminal/muxIcons'
import { matchesRenamedTmuxSession, renameOrderEntries, SESSION_RENAMED_EVENT, type SessionRenamedPayload } from '../terminal/sessionRenamePolicy'
import { RenameSessionDialog } from '../terminal/RenameSessionDialog'
import { currentSessionsReqSeq, isExplicitlyClosedSession, markRead, readSessionsNow, sessionAgents, setScopedLocationTitle, useSessionsFeed, useWaitingCount, type SessionsFeedSnapshot } from '../terminal/agents'
import { usefulSessionTitle } from '../terminal/tmuxRow'
import { formatList, getLang, joinClause, relTime, t } from '../i18n'
import { local, onClearUserStorage } from '../storage'
import { navigate } from '../router'
import { agentsAddress, takeTabs } from '../notifyopen'
import { Confirm, copyText, Dialog, isCoarse, LoadError, MenuLayer, useToast, type MenuItem } from '../components/ui'
import { terminalsHomeViewState, type TerminalsHomeState } from '../terminal/terminalsHomeState'
import { openInNewTab } from '../components/AppLink'
import { estimateSize, useConnect } from '../connect'
import type { TabInfo } from './Terminal'
import { TerminalPage } from './lazyPages'
import { NewTabDialog } from '../terminal/NewSessionDialog'
import { showFront, useTabDrag, useTabSlide } from '../terminal/tabDrag'
import { holdTermMode } from '../terminal/chatSend'
import { chromeVars, corralDark, corralLight } from '../terminal/themes'
import { isDark, setChromeColor, usePrefs } from '../prefs'
import { Rail, StatusBar, useWorkbench } from '../workbench'
import { selectMountedTerminalTabs } from '../terminal/convoPerf'

// Tabs where there is room for them: desktops and tablets (an iPad with a
// keyboard switches with Ctrl+Tab too). Phones keep the session switcher.
const TABS_QUERY = '(min-width: 760px)'
export const AGENTS = 'agents' // (TerminalTabs' current for the agents page)
export const INBOX = 'inbox' // (TerminalTabs' current for the dedicated Inbox v2 workspace)
// (TerminalTabs' current for the terminals' page itself, /t: the terminal last in
// front there, else the first; none running, a page that says so.)
export const TERMINALS = 'terminals'
// The terminal last in front, for /t (the rail's way to the terminals: 11-24,
// the terminals a page of their own, apart from the agents').
// (By its place key, not its id: the same terminal after a gateway restart.)
let lastTerminal: string | null = null
export function useTabsMode(): boolean {
  const [m, setM] = useState(() => window.matchMedia(TABS_QUERY).matches)
  useEffect(() => {
    const mq = window.matchMedia(TABS_QUERY)
    const on = () => setM(mq.matches)
    mq.addEventListener('change', on)
    return () => mq.removeEventListener('change', on)
  }, [])
  return m
}

// Terminals kept connected in the back; the one used longest ago goes first.
const MAX_MOUNTED = 2

// An installed app's window (no tabs of the browser's) passes on the keys a
// terminal app uses for its tabs; a browser keeps them for its own, and some
// of them a page could take from it, so they are taken only there.
const standalone = window.matchMedia('(display-mode: standalone)').matches || (navigator as { standalone?: boolean }).standalone === true
// (iPads say Mac too: their keyboards have ⌘.)
const isMac = /Mac|iPhone|iPad/.test(navigator.platform)
const newTabKey = isMac ? '⌘T' : 'Ctrl+Shift+T'

// The user's running sessions as tabs, like a terminal app's: a tab once
// opened stays connected in the back (up to MAX_MOUNTED), so switching is
// instant. Ctrl+Tab and Ctrl+Shift+Tab go to the next and previous tab; a
// browser keeps them for its own tabs, an installed app passes them on.
// The installed app also has a new tab (⌘T; Ctrl+Shift+T elsewhere, as
// Ctrl+letters belong to the programs) and, on a Mac, ⌘1…⌘8 for a tab by
// its place, ⌘9 for the last and ⌘⇧[ ⌘⇧] for the previous and next;
// Ctrl+Shift+PageUp and PageDown move the tab in front (as in Chrome). No
// key closes a tab: that ends its session.
// Tabs keep their places. A tab is the session it shows: tmux's or herdr's
// session on its host (opened again after a gateway restart or a lost
// connection, it is a new session of the gateway's, in the same place), a
// plain shell itself. Places are kept on this device; a new tab goes last,
// and the user drags a tab to another place (see useTabDrag).
// A tab gone for longer than a reconnection takes loses its place: opened
// again later, it goes last.
// The tmux and herdr tabs of this window, with the gateway's run they were
// of: when it restarts (an update), its sessions end, but what ran in them
// goes on on the host. A tab shown since the page loaded opens itself again
// (see the terminal page); one never shown is opened again from here, so all
// the tabs come back, in their places (kept by host, kind and name).
// Kept in the browser, not the tab: a phone's page put away while the
// gateway restarted is often thrown out, and came back with no word of what
// was open (10-31). Of one account (another signed in here opens none of
// it), and only fresh: a device away for long would open again what was
// closed elsewhere since (KEPT_FRESH: a deploy's restart is minutes; hours
// away, what it saw last is not what was open when it went).
const KEPT_KEY = 'corral.tabsKept2' // (corral.tabsKept: the tab's own, of before)
const KEPT_FRESH = 3 * 60 * 60 * 1000
interface KeptTabs {
  instance: string
  user: number
  at: number // when it was written (ms)
  tabs: { id: string; host_id: number; open: OpenChoice }[]
}
function readKept(user: number | undefined): KeptTabs | null {
  try {
    const k = JSON.parse(local.get(KEPT_KEY) ?? 'null')
    return k && typeof k.instance === 'string' && Array.isArray(k.tabs) && typeof k.at === 'number' && typeof k.user === 'number' && k.user === user ? k : null
  } catch {
    return null
  }
}
const writeKept = (k: KeptTabs) => local.set(KEPT_KEY, JSON.stringify(k))
// (A kept tab open now: the same tab, or one of the same session, as another
// device opened it again: not opened once more.)
const keptOpen = (k: KeptTabs['tabs'][number], running: SessionInfo[]) =>
  running.some((s) => s.id === k.id || (s.host_id === k.host_id && choiceOf(s)?.kind === k.open.kind && sameMuxName(k.open.kind, choiceOf(s)?.name ?? '', k.open.name ?? '')))
const sameMuxName = (kind: string, a: string, b: string) => a === b || (kind === 'herdr' && (a === 'default' ? '' : a) === (b === 'default' ? '' : b))

const ORDER_KEY = 'corral.tabOrder2' // (corral.tabOrder held when each was last seen: another meaning)
const KEEP_GONE_MS = 10 * 60 * 1000
// The session a tab shows (herdr's default session, named or not, is one).
// Several tabs of one tmux or herdr session are told apart by when they were
// opened, so a new one goes last.
const baseKey = (s: SessionInfo) =>
  s.persistence === 'tmux' || s.persistence === 'herdr'
    ? `${s.host_id}|${s.persistence}|${s.persistence === 'herdr' && (s.mux_session ?? '') === 'default' ? '' : (s.mux_session ?? '')}`
    : 'id|' + s.id

// The places as written last where storage would not keep them (blocked or
// full): they hold for this page's life (else the next list undid a move).
let unstored: string | null = null
onClearUserStorage(() => {
  unstored = null
})
function writeOrder(order: [string, number][]) {
  const v = JSON.stringify(order)
  local.set(ORDER_KEY, v)
  unstored = local.get(ORDER_KEY) === v ? null : v
}

// The places, in order, each with when a list first lacked it (0: it was there).
function readOrder(): [string, number][] {
  try {
    const v = JSON.parse(unstored ?? local.get(ORDER_KEY) ?? '[]')
    if (Array.isArray(v)) return v.filter((x) => Array.isArray(x) && typeof x[0] === 'string' && typeof x[1] === 'number')
  } catch {
    /* not ours */
  }
  return []
}

// Each session's place key: the oldest of a session's tabs has its base key,
// the later ones a number after it. (Opened in one second, by their ids: not
// by the list's order, which a move changes.)
const byOpened = (a: SessionInfo, b: SessionInfo) => a.created_at - b.created_at || a.id.localeCompare(b.id)
function placeKeys(list: SessionInfo[]): Map<string, string> {
  const seen = new Map<string, number>()
  const keyOf = new Map<string, string>()
  for (const s of [...list].sort(byOpened)) {
    const base = baseKey(s)
    const n = (seen.get(base) ?? 0) + 1
    seen.set(base, n)
    keyOf.set(s.id, n === 1 ? base : base + '#' + n)
  }
  return keyOf
}

function inPlace(list: SessionInfo[]): SessionInfo[] {
  const now = Date.now()
  const keyOf = placeKeys(list)
  const open = new Set(keyOf.values())
  // Gone longer than a reconnection takes (counted from when a list lacked
  // it, not from the last list: a page in the background asks none): its
  // place is let go, and back later it goes last.
  const order = readOrder()
    .filter(([, gone]) => !(gone && now - gone >= KEEP_GONE_MS))
    .map(([k, gone]): [string, number] => [k, open.has(k) ? 0 : gone || now])
  const known = new Set(order.map(([k]) => k))
  for (const s of [...list].sort(byOpened)) {
    const k = keyOf.get(s.id)!
    if (!known.has(k)) {
      order.push([k, 0])
      known.add(k)
    }
  }
  writeOrder(order)
  const at = new Map(order.map(([k], i) => [k, i]))
  return [...list].sort((a, b) => at.get(keyOf.get(a.id)!)! - at.get(keyOf.get(b.id)!)!)
}

// The user moved the tab of session id to place `to` among the tabs as shown
// (list, in their places as this window last read them: another window may
// have moved some since, and the move is the one the user saw): the open tabs
// take the places they hold, in the order shown with the move; the places
// kept for gone ones stay where they were (back soon, a tab goes back there).
function moveTab(list: SessionInfo[], id: string, to: number) {
  inPlace(list) // (every open tab has a place)
  const keyOf = placeKeys(list)
  const keys = list.map((s) => keyOf.get(s.id)!)
  const from = list.findIndex((s) => s.id === id)
  if (from < 0 || to < 0 || to >= keys.length || from === to) return
  keys.splice(to, 0, keys.splice(from, 1)[0])
  const open = new Set(keys)
  let i = 0
  const order = readOrder().map(([k, gone]): [string, number] => (open.has(k) ? [keys[i++], 0] : [k, gone]))
  writeOrder(order)
}

// The agents' page and the terminals' (11-24: two pages, each its own row of
// tabs — the terminals no longer tabs of the agents' page, nor it one of
// theirs), kept in one frame: going from one to the other leaves the other's
// terminals connected and its conversation as it was, as the tabs did.
// current: the session in front, "agents" (the agents page) or "terminals" (/t).
export function TerminalTabs({ current }: { current: string }) {
  const { me } = useSession()
  const agents = current === AGENTS
  const inbox = current === INBOX
  const agentsShellActive = agents || inbox
  const termId = agentsShellActive || current === TERMINALS ? null : current // (the terminal in front, if one is)
  const [sessions, setSessions] = useState<SessionInfo[] | null>(null)
  const sessionsLoadedRef = useRef(false)
  const [initialError, setInitialError] = useState('')
  const [mounted, setMounted] = useState<string[]>(termId ? [termId] : [])
  const [agentsSeen, setAgentsSeen] = useState(agentsShellActive)
  if (agentsShellActive && !agentsSeen) setAgentsSeen(true)
  const [infos, setInfos] = useState<Record<string, TabInfo>>({})
  const [newOpen, setNewOpen] = useState(false)
  const toast = useToast()

  // A list counts from when it was asked for. Shared with AgentsChat /
  // useRunningSessions / Command Palette via useSessionsFeed(true, 5000) so
  // only one GET /api/sessions timer runs across the page, slowing to 60s when
  // every visible host is covered (or 10s when active hosts are covered with
  // idle uncovered hosts) and refreshing immediately on push.
  const mountedReqIdRef = useRef(currentSessionsReqSeq())
  const feed = useSessionsFeed(true, 5000)
  const [listAt, setListAt] = useState(0)
  // Sessions this page ended, and when: a list asked for before that still
  // has them (one in flight as the tab closed) does not bring them back.
  const endedAt = useRef(new Map<string, number>())
  const triggerLoad = useCallback(() => {
    readSessionsNow()
  }, [])
  const retrySessions = useCallback(() => {
    readSessionsNow()
  }, [])
  // What the tabs are, kept with the gateway's run; tabs gone with a restart
  // opened again (each asked for, shown or not: one shown may not have gone
  // to open itself again yet, and the gateway gives the same tab to both).
  // Ones that need a password are said to, not asked for.
  const reopening = useRef(false)
  const pendingKeepTabsRef = useRef<{ running: SessionInfo[]; inst: string | null; signedIn: number } | null>(null)
  // (Left: what this page still waits for is older than what the page opened next keeps.)
  const leftRef = useRef(false)
  useEffect(() => {
    leftRef.current = false
    return () => {
      leftRef.current = true
      pendingKeepTabsRef.current = null
    }
  }, [])
  const instanceRef = useRef<string | null>(null)
  const userRef = useRef<number | undefined>(undefined) // (whose tabs: as the gateway said, with its run)
  const userGen = useRef(-1) // (the sign-in userRef was told in: another since, it is asked again)
  const keepTabs = async (running: SessionInfo[], inst: string | null, signedIn: number) => {
    if (authGen() !== signedIn) return
    if (reopening.current) {
      pendingKeepTabsRef.current = { running, inst, signedIn }
      return
    }
    if (userGen.current !== signedIn) {
      userRef.current = undefined
      userGen.current = signedIn
    }
    let kept = readKept(userRef.current)
    reopening.current = true
    try {
      // (The gateway's run asked again when tabs went OR when X-Corral-Instance
      // changed — a restart that preserves session IDs leaves gone=false, so we
      // must still refresh kept.instance or the first manual close after deploy
      // would be mistaken for a restart-lost tab and reopened.)
      const gone = !!kept && kept.tabs.some((k) => !running.some((s) => s.id === k.id))
      const instanceChanged = !!inst && !!instanceRef.current && inst !== instanceRef.current
      const b = gone || instanceChanged || !instanceRef.current || userRef.current === undefined ? await probeBootstrap() : { instance: instanceRef.current, user: { id: userRef.current } }
      if (!b?.instance || !b.user || authGen() !== signedIn) return
      instanceRef.current = b.instance
      if (userRef.current !== b.user.id) {
        userRef.current = b.user.id
        kept = readKept(b.user.id)
      }
      // (Which to open again: by host, kind and name, as another device or
      // tab may have opened them again already. Exclude tabs the user already
      // explicitly closed locally so a close before the first post-deploy poll
      // is never undone.)
      const missing = kept ? kept.tabs.filter((k) => !endedAt.current.has(k.id) && !isExplicitlyClosedSession(k.id) && !keptOpen(k, running)) : []
      const user = b.user.id
      // (A list of the run before, or of one not known: asked for again, so it is not kept as this run's.)
      if (b.instance !== inst) {
        loadRef.current()
        return
      }
      if (kept && missing.length && kept.instance !== b.instance && Date.now() - kept.at < KEPT_FRESH) {
        let failed = 0
        for (const k of missing) {
          if (authGen() !== signedIn) return
          if (endedAt.current.has(k.id) || isExplicitlyClosedSession(k.id)) continue
          try {
            const r = await api<SessionInfo | { choices?: unknown }>('POST', '/api/sessions', { host_id: k.host_id, ...estimateSize(), open: k.open })
            if (!('id' in r)) failed++
          } catch {
            failed++
          }
        }
        if (failed) toast(t('tabs.reopenFailed', { n: failed }), true)
        // (Opened once: what the tabs are now is the next list's.)
        if (authGen() !== signedIn) return
        writeKept({ instance: b.instance, user, at: Date.now(), tabs: [] })
        loadRef.current()
        return
      }
      const tabs = running.flatMap((s) => {
        if (isExplicitlyClosedSession(s.id)) return []
        const open = choiceOf(s)
        return open && (open.kind === 'tmux' || open.kind === 'herdr') ? [{ id: s.id, host_id: s.host_id, open }] : []
      })
      if (authGen() !== signedIn || leftRef.current) return
      writeKept({ instance: b.instance, user, at: Date.now(), tabs })
    } finally {
      reopening.current = false
      const next = pendingKeepTabsRef.current
      pendingKeepTabsRef.current = null
      if (next && authGen() === next.signedIn) {
        void keepTabs(next.running, next.inst, next.signedIn)
      }
    }
  }
  const loadRef = useRef<() => void>(triggerLoad)
  loadRef.current = triggerLoad
  const applyFeed = useCallback((snap: SessionsFeedSnapshot) => {
    if (snap.raw === null) {
      if (snap.failed && !sessionsLoadedRef.current && snap.error) {
        setInitialError(errorText(snap.error))
      }
      return
    }
    if (authGen() !== snap.signedIn) return
    const at = snap.fetchedAt || Date.now()
    const running = snap.raw.filter((x) => !x.observed && !x.id.startsWith('obs_') && isActiveSessionState(x.state) && !((endedAt.current.get(x.id) ?? -1) >= at))
    const serverRunning = (snap.serverRaw ?? snap.raw).filter((x) => !x.observed && !x.id.startsWith('obs_') && isActiveSessionState(x.state) && !((endedAt.current.get(x.id) ?? -1) >= at))
    const next = inPlace(running)
    markRead(next, snap.readAtGw)
    sessionsLoadedRef.current = true
    setSessions(next)
    setInitialError('')
    setListAt(at)
    if (snap.reqId === undefined || snap.reqId > mountedReqIdRef.current) {
      void keepTabs(serverRunning, snap.instance || instanceRef.current, snap.signedIn)
    }
  }, [])
  const applyFeedRef = useRef(applyFeed)
  applyFeedRef.current = applyFeed
  const lastFeedSeqRef = useRef(-1)
  const lastRawSeqRef = useRef(-1)
  const prePushTabsRef = useRef<{ id: string; tabs: SessionInfo[] } | null>(null)
  useEffect(() => {
    if (feed.raw === null) {
      if (feed.failed && !sessionsLoadedRef.current && feed.error) {
        setInitialError(errorText(feed.error))
      }
      return
    }
    const cur = currentRef.current
    if (cur && cur !== AGENTS && cur !== INBOX && cur !== TERMINALS) {
      if (feed.raw.some((x) => x.id === cur && isActiveSessionState(x.state))) {
        if (prePushTabsRef.current?.id === cur) prePushTabsRef.current = null
      } else if (prePushTabsRef.current?.id !== cur && tabsRef.current.some((s) => s.id === cur && s.host_id !== 0)) {
        prePushTabsRef.current = { id: cur, tabs: tabsRef.current }
      }
    }
    if (feed.seq !== lastFeedSeqRef.current || !sessionsLoadedRef.current) {
      lastFeedSeqRef.current = feed.seq
      lastRawSeqRef.current = feed.rawSeq
      applyFeedRef.current(feed)
      return
    }
    if (feed.rawSeq !== lastRawSeqRef.current) {
      lastRawSeqRef.current = feed.rawSeq
      if (authGen() !== feed.signedIn) return
      const at = feed.fetchedAt || Date.now()
      const running = feed.raw.filter((x) => !x.observed && !x.id.startsWith('obs_') && isActiveSessionState(x.state) && !((endedAt.current.get(x.id) ?? -1) >= at))
      setSessions(inPlace(running))
    }
  }, [feed])
  // (Page title and app icon badge are owned globally by App's WaitingTitleSync.)
  // A session just opened shows its tab with its name. (Not when mounted:
  // the effect above has asked already, and a second ask would be queued.)
  const currentSeen = useRef(false)
  useEffect(() => {
    if (!currentSeen.current) return void (currentSeen.current = true)
    triggerLoad()
  }, [current, triggerLoad])

  // The current one moves to the end of the mounted list; the oldest non-uploading tab is let go.
  const mountedAt = useRef(new Map<string, number>())
  const infosRef = useRef(infos)
  infosRef.current = infos
  useEffect(() => {
    if (!termId) return // (no terminal of its own: the others stay as they are)
    if (!mountedAt.current.has(termId)) mountedAt.current.set(termId, Date.now())
    const uploadingIds = new Set(Object.entries(infosRef.current).filter(([, i]) => i.uploading).map(([k]) => k))
    setMounted((m) => {
      const kept = selectMountedTerminalTabs(m, termId, uploadingIds, MAX_MOUNTED)
      for (const id of m) if (!kept.includes(id)) mountedAt.current.delete(id)
      return kept.length === m.length && kept.every((x, i) => x === m[i]) ? m : kept
    })
  }, [termId])
  // Once a protected upload finishes on a background tab, evict any excess tabs beyond MAX_MOUNTED.
  useEffect(() => {
    const uploadingIds = new Set(Object.entries(infos).filter(([, i]) => i.uploading).map(([k]) => k))
    if (termId) uploadingIds.add(termId)
    setMounted((m) => {
      if (m.length <= MAX_MOUNTED) return m
      const kept = selectMountedTerminalTabs(m, null, uploadingIds, MAX_MOUNTED)
      for (const id of m) if (!kept.includes(id)) mountedAt.current.delete(id)
      return kept.length === m.length && kept.every((x, i) => x === m[i]) ? m : kept
    })
  }, [infos, termId])
  // A mounted session that ended goes (unless shown): one missing from a list
  // asked for after it was opened (an older list may simply not have it yet).
  useEffect(() => {
    if (!sessions) return
    setMounted((m) => {
      // (One being opened again by itself stays until that is done.)
      const next = m.filter((x) => x === current || sessions.some((s) => s.id === x) || (mountedAt.current.get(x) ?? 0) >= listAt || infos[x]?.reopening)
      for (const id of m) if (!next.includes(id)) mountedAt.current.delete(id)
      return next.length === m.length ? m : next
    })
  }, [sessions, listAt, current, infos])

  // A tab let go of tells no more: what its page last said goes (the session
  // list's word stands for it again).
  useEffect(() => {
    setInfos((all) => {
      const keys = Object.keys(all).filter((k) => mounted.includes(k))
      return keys.length === Object.keys(all).length ? all : Object.fromEntries(keys.map((k) => [k, all[k]]))
    })
  }, [mounted])
  const onInfo = useCallback((id: string, i: TabInfo) => {
    setInfos((all) => {
      const old = all[id]
      return old && old.status === i.status && old.statusText === i.statusText && old.waiting === i.waiting && old.done === i.done && old.working === i.working && old.hasAgents === i.hasAgents && old.reopening === i.reopening && old.uploading === i.uploading ? all : { ...all, [id]: i }
    })
  }, [])

  // The tabs: the running sessions, and the current one even before the list
  // has it (just opened) or after it ended (its end is shown).
  const tabs = useMemo(() => {
    const list = sessions ?? []
    return !termId || list.some((s) => s.id === termId) ? list : [...list, { id: termId, host_id: 0, host_name: '', title: '' } as SessionInfo]
  }, [sessions, termId])

  // The terminals' page itself (/t): the terminal last in front there, else
  // the first; none running, it stays, saying so.
  useEffect(() => {
    if (!termId || !sessions) return
    const k = placeKeys(sessions).get(termId)
    if (k) lastTerminal = k // (only once the list has it: not a tab still reopening)
  }, [termId, sessions])
  useEffect(() => {
    if (current !== TERMINALS || !sessions?.length) return
    const keyOf = placeKeys(sessions)
    const to = sessions.find((s) => keyOf.get(s.id) === lastTerminal) ?? sessions[0]
    navigate('/t/' + to.id, true)
  }, [current, sessions])

  // A tab moved by the user: its place is kept, and the bar shows it there now.
  const sessionsRef = useRef(sessions)
  sessionsRef.current = sessions
  const move = useCallback((id: string, to: number) => {
    const l = sessionsRef.current
    if (!l) return
    const from = l.findIndex((s) => s.id === id)
    if (from < 0 || to < 0 || to >= l.length || from === to) return
    moveTab(l, id, to)
    // (Shown moved whether or not the place could be kept: storage may be blocked.)
    const next = [...l]
    next.splice(to, 0, next.splice(from, 1)[0])
    setSessions(next)
  }, [])

  // (Within the page in front: the terminals' tabs go round among themselves.)
  const go = useCallback(
    (dir: 1 | -1) => {
      const ids = tabs.map((s) => s.id)
      const i = termId ? ids.indexOf(termId) : -1
      if (ids.length < 2 || i < 0) return
      navigate('/t/' + ids[(i + dir + ids.length) % ids.length], true)
    },
    [tabs, termId],
  )
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      // (Not under a dialog: it keeps the keys and the focus.)
      // (Nor while an input method composes: the key is its.)
      if (e.altKey || e.isComposing || e.keyCode === 229 || modalShown()) return
      // T and the brackets by the character the layout gives (Dvorak's T is
      // where QWERTY has K), by the key's place only where it gives none
      // (Cyrillic). The digits by place: a French keyboard's ⌘1 is ⌘&, as in
      // the Mac's own apps.
      const plain = /^[\x21-\x7e]$/.test(e.key)
      const isT = e.key.toLowerCase() === 't' || (!plain && e.code === 'KeyT')
      const bracket = e.key === '{' || (!plain && e.code === 'BracketLeft') ? -1 : e.key === '}' || (!plain && e.code === 'BracketRight') ? 1 : 0
      let act: (() => void) | null = null
      // (In an installed app only, as the rest: in a browser's tab the
      // browser has Ctrl+Tab; where it did not, the program would lose it.)
      // (The terminals' keys on their page; the agents' page has one tab yet, and keeps them as a page does.)
      const terms = current !== AGENTS && current !== INBOX
      if (standalone && terms && e.key === 'Tab' && e.ctrlKey && !e.metaKey) {
        if (termId) act = () => go(e.shiftKey ? -1 : 1) // (one tab only: still not the program's)
      } else if (standalone && terms && e.ctrlKey && e.shiftKey && !e.metaKey && (e.key === 'PageUp' || e.key === 'PageDown')) {
        // (At either end it goes nowhere, and the program does not get it either.)
        const i = tabs.findIndex((s) => s.id === termId && s.host_id !== 0)
        const to = i + (e.key === 'PageUp' ? -1 : 1)
        act = () => termId && i >= 0 && to >= 0 && to < tabs.filter((s) => s.host_id !== 0).length && move(termId, to)
      } else if (standalone && terms && isMac && e.metaKey && !e.ctrlKey) {
        const digit = /^Digit([1-9])$/.exec(e.code)
        if (isT && !e.shiftKey) act = () => setNewOpen(true)
        else if (digit && !e.shiftKey) {
          // (As the bar shows them.)
          const ids = tabs.map((s) => s.id)
          const n = Number(digit[1])
          const to = n === 9 ? ids[ids.length - 1] : ids[n - 1]
          act = () => to && to !== termId && navigate('/t/' + to, true)
        } else if (bracket && e.shiftKey) act = () => go(bracket as 1 | -1)
      } else if (standalone && terms && !isMac && e.ctrlKey && e.shiftKey && !e.metaKey && isT) act = () => setNewOpen(true)
      if (!act) return
      // Before the terminal's own listeners: the program never sees it.
      e.preventDefault()
      e.stopPropagation()
      // One step per press: a key held a little long repeats (after the
      // system's delay, which can be short), and each repeat went one tab on.
      if (!e.repeat) act()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [go, move, tabs, current, termId])

  // A notification of another session (tapped while this window shows
  // tabs) opens as its tab here, with what its address asks for (?reply=).
  useEffect(() => {
    takeTabs((u) => {
      if (!(/^\/t\/[0-9a-f]+$/.test(u.pathname) || agentsAddress(u)) || modalShown()) return false
      if (u.searchParams.get('convo') === '1') {
        // (An address from before the agents page: there, at that agent.)
        const to = new URLSearchParams({ s: u.pathname.slice(3) })
        if (u.searchParams.get('pane')) to.set('pane', u.searchParams.get('pane')!)
        navigate('/agents?' + to)
        return true
      }
      navigate(u.pathname + u.search)
      return true
    })
    return () => takeTabs(null)
  }, [])

  const { connect, cancel, busyHost, dialogs } = useConnect((s) => {
    setNewOpen(false)
    navigate('/t/' + s.id)
  })
  // The host's own questions (what to open, a password) replace the list.
  useEffect(() => {
    if (dialogs) setNewOpen(false)
  }, [dialogs])

  // A session the user ended or disconnected: only switch tabs when it was
  // the currently active tab; closing a background tab keeps the current
  // terminal and its focus untouched (item 074).
  // (Read when it happens: the confirmation holds an older copy of this.)
  const tabsRef = useRef(tabs)
  tabsRef.current = tabs
  const activeTermSession = termId ? tabs.find((s) => s.id === termId) ?? null : null
  const activeTerminalTitle = activeTermSession?.host_name
    ? `${activeTermSession.host_name} · ${sessionWhich(activeTermSession, tabs)}`
    : null
  useEffect(() => {
    if (agentsShellActive) return
    setScopedLocationTitle('terminal', activeTerminalTitle)
  }, [agentsShellActive, activeTerminalTitle])
  useEffect(() => () => setScopedLocationTitle('terminal', null), [])
  const currentRef = useRef(current)
  currentRef.current = current
  const endTab = (id: string, snapTabs?: SessionInfo[]) => {
    const baseTabs = snapTabs ?? (prePushTabsRef.current?.id === id ? prePushTabsRef.current.tabs : tabsRef.current)
    if (prePushTabsRef.current?.id === id) prePushTabsRef.current = null
    const nextRoute = nextRouteAfterClosingTab(baseTabs, id, currentRef.current, tabsRef.current)
    endedAt.current.set(id, Date.now())
    setSessions((l) => l && l.filter((s) => s.id !== id))
    if (nextRoute !== null) navigate(nextRoute, true)
    loadRef.current()
  }
  const applyBatchClosed = (keep: SessionInfo, succeeded: SessionInfo[]) => {
    if (succeeded.length === 0) {
      loadRef.current()
      return
    }
    const gone = new Set(succeeded.map((x) => x.id))
    for (const id of gone) endedAt.current.set(id, Date.now())
    setSessions((l) => l && l.filter((x) => !gone.has(x.id)))
    const nextRoute = nextRouteAfterBatchClose(tabsRef.current, gone, keep.id, currentRef.current)
    if (nextRoute !== null) navigate(nextRoute, true)
    loadRef.current()
  }

  // Closing a tab detaches from the gateway session; ending a session kills tmux / stops herdr on the host.
  const [closing, setClosing] = useState<SessionInfo | null>(null)
  const [ending, setEnding] = useState<SessionInfo | null>(null)
  // (Several at once, from a tab's menu: the others, or those to its right.)
  const [closingMany, setClosingMany] = useState<{ keep: SessionInfo; list: SessionInfo[] } | null>(null)
  const [renaming, setRenaming] = useState<SessionInfo | null>(null)
  const [hasHosts, setHasHosts] = useState<boolean | null>(null)
  const [savedHosts, setSavedHosts] = useState<Host[]>([])
  const hasHostsRef = useRef<boolean | null>(null)
  const [discoveredShells, setDiscoveredShells] = useState<DiscoveredShell[]>([])
  const [attachingShellKey, setAttachingShellKey] = useState<string | null>(null)
  const homeState = terminalsHomeViewState(sessions, !!initialError)
  useEffect(() => {
    if (current !== TERMINALS || homeState !== 'empty') return
    let cancelled = false
    void api<{ shells: DiscoveredShell[] }>('GET', '/api/discovered-shells')
      .then((res) => {
        if (!cancelled && Array.isArray(res?.shells)) {
          setDiscoveredShells(res.shells)
        }
      })
      .catch(() => {})
    const ctl = createLoadRetryController<Host[]>({
      load: (signal) => api<Host[]>('GET', '/api/hosts', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => hasHostsRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (list) => {
        if (!Array.isArray(list)) throw new Error('invalid hosts payload')
        const val = list.length > 0
        hasHostsRef.current = val
        setHasHosts(val)
        setSavedHosts(list)
      },
      onError: () => {},
    })
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      cancelled = true
      unbind()
    }
  }, [current, homeState])

  const attachDiscoveredShell = useCallback(
    async (sh: DiscoveredShell) => {
      if (sh.attached_session_id) {
        navigate('/t/' + sh.attached_session_id)
        return
      }
      const key = `${sh.host_id}|${sh.mux_kind}|${sh.socket_path ?? ''}|${sh.session_id ?? sh.session_name}`
      setAttachingShellKey(key)
      try {
        const h = await api<Host>('GET', `/api/hosts/${sh.host_id}`)
        const open: OpenChoice =
          sh.mux_kind === 'herdr'
            ? { kind: 'herdr', name: sh.session_name === 'default' ? '' : sh.session_name }
            : {
                kind: 'tmux',
                name: sh.session_name,
                ...(sh.session_id ? { session_id: sh.session_id } : {}),
                ...(sh.socket_path ? { tmux_socket: sh.socket_path } : {}),
              }
        connect(h, open)
      } catch (e) {
        toast(errorText(e), true)
      } finally {
        setAttachingShellKey((cur) => (cur === key ? null : cur))
      }
    },
    [connect, toast],
  )

  // Keep tab order, lastTerminal, and displayed names in sync immediately when
  // any terminal session is renamed (from the tab menu or the terminal menu).
  useEffect(() => {
    const onRenamed = (e: Event) => {
      const d = (e as CustomEvent<SessionRenamedPayload>).detail
      if (!d) return
      if (d.persistence === 'tmux' && d.oldMuxSession && d.newMuxSession && d.oldMuxSession !== d.newMuxSession) {
        const res = renameOrderEntries(readOrder(), d.host_id, 'tmux', d.oldMuxSession, d.newMuxSession)
        if (res.changed) writeOrder(res.order)
        const oldPrefix = `${d.host_id}|tmux|${d.oldMuxSession}`
        const newPrefix = `${d.host_id}|tmux|${d.newMuxSession}`
        if (lastTerminal === oldPrefix) lastTerminal = newPrefix
        else if (lastTerminal?.startsWith(oldPrefix + '#')) lastTerminal = newPrefix + lastTerminal.slice(oldPrefix.length)
      }
      setSessions((list) =>
        list
          ? list.map((s) => {
              if (s.id === d.id) return { ...s, mux_session: d.newMuxSession, display_name: d.newDisplayName || undefined }
              if (matchesRenamedTmuxSession(s, d)) {
                return { ...s, mux_session: d.newMuxSession }
              }
              if (
                d.persistence === 'herdr' &&
                s.host_id === d.host_id &&
                s.persistence === 'herdr' &&
                sameMuxName('herdr', s.mux_session ?? '', d.oldMuxSession)
              ) {
                return { ...s, display_name: d.newDisplayName || undefined }
              }
              return s
            })
          : list,
      )
      loadRef.current()
    }
    window.addEventListener(SESSION_RENAMED_EVENT, onRenamed)
    return () => window.removeEventListener(SESSION_RENAMED_EVENT, onRenamed)
  }, [])

  // (The agents' page draws its own tabs, its conversations': from here only the way to the terminals' page.)
  const bar = agentsShellActive ? <PageSwitch agentsPage /> : <TabBar tabs={tabs} current={current} infos={infos} onNew={() => setNewOpen(true)} onMove={move} onRename={setRenaming} onClose={setClosing} onCloseMany={(keep, list) => setClosingMany({ keep, list })} onEnd={setEnding} />
  // (The tab shown is drawn in the same frame as the one left goes: not a
  // frame later, once the effect above has mounted it — a frame of neither,
  // the page's own background, flashed between them.)
  const drawn = termId && !mounted.includes(termId) ? [...mounted, termId] : mounted
  return (
    <>
      {drawn.map((id) => (
        <TerminalPage key={id} id={id} active={id === current} tabs={bar} onInfo={onInfo} onEnd={() => endTab(id)} />
      ))}
      {current === TERMINALS && (
        <TerminalsHome
          bar={bar}
          state={homeState}
          hasHosts={hasHosts}
          hosts={savedHosts}
          busyHost={busyHost}
          onConnectHost={(h) => connect(h)}
          discoveredShells={discoveredShells}
          attachingShellKey={attachingShellKey}
          onAttachShell={(sh) => void attachDiscoveredShell(sh)}
          errorText={initialError}
          onRetry={() => {
            setInitialError('')
            retrySessions()
          }}
          onNew={() => setNewOpen(true)}
        />
      )}
      {/* (Kept once shown, as the terminals are: what it is sending, and what was sent, stay.) */}
      {agentsSeen && (
        <AgentsChatGate userId={me?.id}>
          <AgentsChat bar={bar} active={agentsShellActive} surface={inbox ? 'inbox' : 'workbench'} />
        </AgentsChatGate>
      )}
      {newOpen && (
        <NewTabDialog
          busyHost={busyHost}
          onPick={(h) => connect(h)}
          onClose={() => {
            cancel() // (a connection under way is dropped, not opened later)
            setNewOpen(false)
          }}
        />
      )}
      {dialogs}
      {closingMany && (
        <CloseManyTabsDialog
          keep={closingMany.keep}
          initialList={closingMany.list}
          allTabs={tabs}
          onApplyClosed={applyBatchClosed}
          onClose={() => setClosingMany(null)}
        />
      )}
      {renaming && <RenameSessionDialog session={renaming} onClose={() => setRenaming(null)} />}
      {closing && (() => {
        const pol = sessionClosePolicy(closing)
        const name = sessionWhich(closing, tabs)
        const sub = closing.host_name
          ? closing.created_at
            ? `${closing.host_name} · ${t('hosts.startedAgo', { when: relTime(closing.created_at) })}`
            : closing.host_name
          : undefined
        return (
          <Confirm
            title={t(pol.titleKey, { name })}
            sub={sub}
            body={t(pol.bodyKey)}
            confirm={t(pol.actionKey)}
            danger={pol.danger}
            onClose={() => setClosing(null)}
            onConfirm={async () => {
              const snapTabs = tabsRef.current
              await api('DELETE', '/api/sessions/' + closing.id)
              endTab(closing.id, snapTabs)
            }}
          />
        )
      })()}
      {ending && (
        <EndSessionConfirm
          session={ending}
          all={tabs}
          onClose={() => setEnding(null)}
          onEnded={() => endTab(ending.id)}
        />
      )}
    </>
  )
}

function TabBar(p: { tabs: SessionInfo[]; current: string; infos: Record<string, TabInfo>; onNew: () => void; onMove: (id: string, to: number) => void; onRename: (s: SessionInfo) => void; onClose: (s: SessionInfo) => void; onCloseMany: (keep: SessionInfo, list: SessionInfo[]) => void; onEnd: (s: SessionInfo) => void }) {
  const toast = useToast()
  const { notifySubagents } = usePrefs()
  // A tab's own menu, at a right click (or the menu key) — as a browser's
  // tabs have one (11-15): open it in a window of its own, copy its link, a
  // new session, rename, move it to either end, close it or the others. Closing
  // ends sessions: asked first, as the close is.
  const [menu, setMenu] = useState<{ id: string; anchor: DOMRect } | null>(null)
  const menuItems = (s: SessionInfo): MenuItem[] => {
    const open = p.tabs.filter((x) => x.host_id !== 0 && x.host_name)
    const at = open.findIndex((x) => x.id === s.id)
    const others = open.filter((x) => x.id !== s.id)
    const right = at < 0 ? [] : open.slice(at + 1)
    const url = location.origin + '/t/' + s.id
    const closePol = sessionClosePolicy(s)
    const othersPol = batchClosePolicy(others)
    const rightPol = batchClosePolicy(right)
    return [
      { label: t('tabs.menu.rename'), icon: <TextCursorInput size={16} />, onSelect: () => p.onRename(s) },
      { label: t('tabs.menu.window'), icon: <ExternalLink size={16} />, separator: true, onSelect: () => openInNewTab(url) },
      { label: t('tabs.menu.copyLink'), icon: <Link2 size={16} />, onSelect: () => void copyText(url).then((ok) => toast(ok ? t('tabs.menu.copied') : url)) },
      { label: t('tabs.new'), icon: <Plus size={16} />, onSelect: p.onNew },
      { label: t('tabs.menu.first'), icon: <ArrowLeftToLine size={16} />, separator: true, disabled: at <= 0, onSelect: () => p.onMove(s.id, 0) },
      { label: t('tabs.menu.last'), icon: <ArrowRightToLine size={16} />, disabled: at < 0 || at === open.length - 1, onSelect: () => p.onMove(s.id, open.length - 1) },
      { label: t(closePol.actionKey), icon: <X size={16} />, separator: true, danger: closePol.danger, onSelect: () => p.onClose(s) },
      {
        label: t(others.length > 0 && !othersPol.danger ? 'tabs.menu.disconnectOthers' : 'tabs.menu.closeOthers', { n: others.length }),
        icon: <span className="menu-icon-space" />,
        danger: others.length > 0 && othersPol.danger,
        disabled: !others.length,
        onSelect: () => p.onCloseMany(s, others),
      },
      {
        label: t(right.length > 0 && !rightPol.danger ? 'tabs.menu.disconnectRight' : 'tabs.menu.closeRight', { n: right.length }),
        icon: <span className="menu-icon-space" />,
        danger: right.length > 0 && rightPol.danger,
        disabled: !right.length,
        onSelect: () => p.onCloseMany(s, right),
      },
      ...(canEndRemoteSession(s)
        ? [{ label: t(endRemoteSessionKeys(s.persistence).menuKey), icon: <Power size={16} />, danger: true, separator: true, onSelect: () => p.onEnd(s) }]
        : []),
    ]
  }
  const menuTab = menu && p.tabs.find((x) => x.id === menu.id)
  const ref = useRef<HTMLElement>(null)
  const shown = p.tabs
  // (The tab of a session just opened, not in the list yet, stays last.)
  const movable = shown.filter((s) => s.host_id !== 0).map((s) => s.id)
  const { drag, onPointerDown, offset, dragged, moved, dropped } = useTabDrag(ref, movable, p.current, p.onMove)
  // The current tab is scrolled into view when it changes, or the tabs do
  // (moved by a key too; not by a drag: the tab dragged is where it was let go).
  const order = shown.map((s) => s.id).join()
  useTabSlide(ref, order, dropped, !!drag)
  useEffect(() => {
    if (moved.current) {
      moved.current = false
      return
    }
    showFront(ref.current)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [p.current, order])
  const which = (s: SessionInfo) => sessionWhich(s, p.tabs)
  // Tabs beyond either end of the bar: that end fades out (ux1101 T27).
  const [fade, setFade] = useState('')
  useEffect(() => {
    const el = ref.current
    if (!el) return
    const look = () => {
      const l = el.scrollLeft > 1
      const r = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
      setFade((l ? ' fade-l' : '') + (r ? ' fade-r' : ''))
    }
    const onWheel = (e: WheelEvent) => {
      if (el.scrollWidth <= el.clientWidth + 1 || e.ctrlKey) return
      if (Math.abs(e.deltaY) > Math.abs(e.deltaX)) {
        e.preventDefault()
        el.scrollLeft += e.deltaY
      }
    }
    look()
    el.addEventListener('scroll', look, { passive: true })
    el.addEventListener('wheel', onWheel, { passive: false })
    const ro = new ResizeObserver(look)
    ro.observe(el)
    for (const c of el.children) ro.observe(c)
    return () => {
      el.removeEventListener('scroll', look)
      el.removeEventListener('wheel', onWheel)
      ro.disconnect()
    }
  }, [order])
  return (
    <>
    <PageSwitch />
    <nav className={'term-tabs' + (drag ? ' dragging' : '') + fade} aria-label={t('tabs.label')} ref={ref}>
      {shown.map((s) => {
        const info = p.infos[s.id]
        // (Its host kept as long as it fits: what follows gives way first — ux1101 T27.)
        const name = s.host_name ? (
          <>
            <span className="term-tab-host">{s.host_name}</span>
            <span className="term-tab-which mux-name">{which(s)}</span>
          </>
        ) : (
          t('term.connecting')
        )
        const quiet = !info || info.status === 's-open'
        // Agents: as the tab's mounted herdr page tells, else via the shared sessionAgents helper (respecting notifySubagents).
        const ag = info?.hasAgents ? null : sessionAgents(s, { notifySubagents })
        const waiting = info?.hasAgents ? info.waiting : ag && !ag.lost ? ag.waiting : 0
        const done = info?.hasAgents ? info.done : ag && !ag.lost ? ag.done : 0
        const working = info?.hasAgents ? info.working : ag && !ag.lost ? ag.working : 0
        const mux = sessionMuxKind(s)
        const hostShort = s.meta?.t === 'tmux' ? s.meta.host_short : undefined
        const extraTitle = usefulSessionTitle(s.title, { which: which(s), hostName: s.host_name, hostShort })
        const agents = [waiting && (waiting === 1 ? t('herdr.waitingOne') : t('herdr.waiting', { n: waiting })), working && t('herdr.working', { n: working }), !waiting && done && t('herdr.done', { n: done })].filter(Boolean).join(' · ')
        const tipBase = s.host_name ? (mux ? sessionOptionLabel(s) : `${s.host_name} · ${which(s)}`) : ''
        const tip = [tipBase, extraTitle, info?.statusText, agents].filter(Boolean).join(' · ')
        const j = movable.indexOf(s.id)
        const dx = j < 0 ? 0 : offset(j)
        return (
          // (A tab and its close, side by side: the close is not inside the
          // button that goes to it — 11-14, closing one asked a menu before.)
          <div
            key={s.id}
            data-tab={s.id}
            className={'term-tab has-x' + (drag?.id === s.id ? ' held' : '')}
            data-place={j < 0 ? undefined : j}
            style={dx ? { transform: `translateX(${dx}px)` } : undefined}
            aria-current={s.id === p.current ? 'page' : undefined}
            title={tip}
            onPointerDown={j < 0 ? undefined : (e) => onPointerDown(e, s.id, j)}
            // (The middle button closes it, as a browser's tab — asked first, as the close is; mousedown prevents autoscroll.)
            onMouseDown={(e) => e.button === 1 && s.host_name && e.preventDefault()}
            onAuxClick={(e) => e.button === 1 && s.host_name && (e.preventDefault(), p.onClose(s))}
            onContextMenu={
              s.host_name
                ? (e) => {
                    e.preventDefault()
                    // (From the keyboard's menu key: at the tab, not at 0,0.)
                    const r = e.clientX || e.clientY ? new DOMRect(e.clientX, e.clientY, 0, 0) : e.currentTarget.getBoundingClientRect()
                    setMenu({ id: s.id, anchor: r })
                  }
                : undefined
            }
          >
          <button
            type="button"
            className="term-tab-main"
            aria-current={s.id === p.current ? 'page' : undefined}
            onClick={(e) => {
              if (dragged()) return
              if (s.id !== p.current) return navigate('/t/' + s.id, true)
              const pt = (e.nativeEvent as PointerEvent).pointerType
              if (s.host_name && (pt ? pt === 'touch' || pt === 'pen' : isCoarse())) {
                setMenu({ id: s.id, anchor: e.currentTarget.getBoundingClientRect() })
              }
            }}
          >
            {/* (A connection's trouble before agents at work: it is the one to see to.) */}
            {!quiet && <span className={'term-tab-dot ' + info.status} aria-hidden="true" />}
            {mux && <MuxIcon kind={mux} size={13} className="term-tab-mux-ic" />}
            <span className="term-tab-name">{name}</span>
            {/* (The terminal's own title — a path, a prompt — is in the tab's tooltip and the
                switcher, not on the tab: "host · which" is what tells tabs apart, 11-05.) */}
            {waiting > 0 && (
              <span className="term-tab-count term-tab-wait" aria-label={waiting === 1 ? t('herdr.waitingOne') : t('herdr.waiting', { n: waiting })}>
                <span className="term-tab-sdot" aria-hidden="true" />
                {waiting}
              </span>
            )}
            {/* Agents at work: a dot and a count as the others are, not a turning
                ring that reads as the tab still loading (ux1101 T28). One mark
                for every state, its colour telling which (redesign 11-23). */}
            {working > 0 && (
              <span className="term-tab-count term-tab-busy" role="img" aria-label={t('herdr.working', { n: working })}>
                <span className="term-tab-sdot" aria-hidden="true" />
                {working}
              </span>
            )}
            {/* (Finished and not looked at yet, when none waits.) */}
            {waiting === 0 && done > 0 && (
              <span className="term-tab-count term-tab-done" aria-label={t('herdr.done', { n: done })}>
                <span className="term-tab-sdot" aria-hidden="true" />
                {done}
              </span>
            )}
          </button>
          {s.host_name && (() => {
            const xPol = sessionClosePolicy(s)
            return (
              <button
                type="button"
                className="term-tab-x"
                aria-label={t(xPol.disconnectOnly ? 'tabs.disconnectTab' : 'tabs.closeTab', { name: s.host_name + ' · ' + which(s) })}
                title={t(xPol.actionKey)}
                onPointerDown={(e) => e.stopPropagation()}
                onClick={() => p.onClose(s)}
              >
                <X size={14} aria-hidden="true" />
              </button>
            )
          })()}
          </div>
        )
      })}
    </nav>
    {menu && menuTab && (
      <MenuLayer
        label={t('tabs.menu.label', { name: (menuTab.host_name ?? '') + ' · ' + which(menuTab) })}
        heading={(menuTab.host_name ?? '') + ' · ' + which(menuTab)}
        anchor={menu.anchor}
        at="point"
        sheet={isCoarse()}
        trigger={() => ref.current?.querySelector<HTMLElement>(`[data-tab="${menu.id}"] .term-tab-main`) ?? null}
        items={menuItems(menuTab)}
        onClose={() => setMenu(null)}
      />
    )}
    {/* (Outside the tabs that scroll: always in sight — ux1101 N2.) */}
    <button type="button" className="icon-btn term-tab-new" onClick={p.onNew} aria-label={t('tabs.new')} aria-keyshortcuts={standalone ? (isMac ? 'Meta+T' : 'Control+Shift+T') : undefined} title={standalone ? `${t('tabs.new')} (${newTabKey})` : t('tabs.new')}>
        <Plus size={17} />
      </button>
    </>
  )
}

// The way between the agents' page and the terminals' where no rail is (700
// to 760 wide): what the rail does wider. Agents waiting, on its agents' half.
export function PageSwitch({ agentsPage, waiting }: { agentsPage?: boolean; waiting?: number }) {
  const wb = useWorkbench()
  const globalWaiting = useWaitingCount(false)
  const count = waiting ?? (globalWaiting.n ?? 0)
  if (wb) return null
  return (
    <div className="term-pages" role="group" aria-label={t('tabs.pages')}>
      <button type="button" className="term-page" aria-current={agentsPage ? 'page' : undefined} onClick={() => !agentsPage && navigate('/agents')} title={t('nav.agents')} aria-label={count > 0 ? joinClause(t('nav.agents'), t('nav.waitingN', { n: count })) : t('nav.agents')}>
        <Bot size={15} aria-hidden="true" />
        {count > 0 && <span className="term-page-badge" aria-hidden="true">{count > 99 ? '99+' : count}</span>}
      </button>
      <button type="button" className="term-page" aria-current={agentsPage ? undefined : 'page'} onClick={() => agentsPage && navigate('/t')} title={t('nav.terminals')} aria-label={t('nav.terminals')}>
        <SquareTerminal size={15} aria-hidden="true" />
      </button>
    </div>
  )
}

function formatDiscoveredShellsHint(n: number): string {
  const raw = t('terms.discoveredShellsHint', { n })
  if (n === 1 && getLang() === 'en') {
    return raw.replace(/\b1 plain-shell sessions\b/, '1 plain-shell session')
  }
  return raw
}

function formatDiscoveredShellPanes(n: number): string {
  const raw = t('terms.discoveredShellPanes', { n })
  if (n === 1 && getLang() === 'en') {
    return raw.replace(/\b1 panes\b/, '1 pane')
  }
  return raw
}

// The terminals' page with none of them in front (/t): shows loading on the
// initial fetch, an error with retry if that fails, or a desktop quick-connect
// workspace once confirmed.
function TerminalsHome({
  bar,
  state,
  hasHosts,
  hosts = [],
  busyHost = null,
  onConnectHost,
  discoveredShells = [],
  attachingShellKey = null,
  onAttachShell,
  errorText: errMsg,
  onRetry,
  onNew,
}: {
  bar: React.ReactNode
  state: TerminalsHomeState
  hasHosts?: boolean | null
  hosts?: Host[]
  busyHost?: number | null
  onConnectHost?: (h: Host) => void
  discoveredShells?: DiscoveredShell[]
  attachingShellKey?: string | null
  onAttachShell?: (sh: DiscoveredShell) => void
  errorText?: string
  onRetry?: () => void
  onNew: () => void
}) {
  const wb = useWorkbench()
  usePrefs() // (drawn again when the theme changes, the system's included)
  const scheme = isDark() ? corralDark : corralLight
  useEffect(() => holdTermMode(), [])
  useEffect(() => {
    const desktopBar = window.matchMedia('(pointer: fine)').matches
    setChromeColor(desktopBar ? (scheme.dark ? '#15181d' : '#f6f7f9') : null)
    document.documentElement.classList.toggle('term-dark', scheme.dark)
  }, [scheme])
  const hasDiscovered = discoveredShells.length > 0
  return (
    <div className={'term-root terms-home ' + (scheme.dark ? 'dark' : 'light') + (wb ? ' wb-on' : '')} style={chromeVars(scheme) as React.CSSProperties}>
      <header className="term-bar">
        {/* (The way back to the hosts is the rail's, on the workbench.) */}
        {!wb && (
          <button type="button" className="icon-btn" onClick={() => navigate('/hosts')} aria-label={t('term.backToHosts')} title={t('term.backToHosts')}>
            <ChevronLeft size={20} />
          </button>
        )}
        {bar}
      </header>
      <div className="term-body">
        {state === 'loading' && (
          <div className="agents-chat-empty" role="status">
            <p className="hint">{t('common.loading')}</p>
          </div>
        )}
        {state === 'error' && (
          <div className="agents-chat-empty">
            <LoadError text={errMsg || t('term.sessionsFailed')} onRetry={onRetry ?? (() => {})} />
          </div>
        )}
        {state === 'empty' && (() => {
          const emptyLead = hasHosts === false ? t('terms.noneNoHosts') : t('terms.none')
          return hasHosts === false ? (
            <div className="agents-chat-empty">
              <p>{emptyLead}</p>
              <div className="agents-chat-empty-acts">
                <button type="button" className="btn btn-primary" onClick={() => navigate('/hosts/new')}>
                  <Plus size={16} aria-hidden="true" />
                  {t('hosts.addFirst')}
                </button>
                <button type="button" className="btn btn-ghost" onClick={() => navigate('/hosts')}>
                  <Server size={16} aria-hidden="true" />
                  {t('agents.toHosts')}
                </button>
              </div>
            </div>
          ) : (
            <div className="terms-hub-body">
              <div className={'terms-hub-grid' + (hasDiscovered ? ' has-two-cols' : '')}>
                <section className="terms-hub-panel" aria-label={t('nav.hosts')}>
                  <header className="terms-hub-panel-head">
                    <span className="terms-hub-panel-title">
                      <Server size={14} aria-hidden="true" />
                      <span>{t('nav.hosts')}</span>
                      {hosts.length > 0 && <span className="terms-hub-panel-count">{hosts.length}</span>}
                    </span>
                    <div className="terms-hub-panel-acts">
                      <button type="button" className="btn btn-sm btn-ghost" onClick={() => navigate('/hosts')}>
                        {t('agents.toHosts')}
                      </button>
                      <button type="button" className="btn btn-sm btn-primary" onClick={onNew}>
                        <Plus size={14} aria-hidden="true" />
                        <span>{t('tabs.new')}</span>
                      </button>
                    </div>
                  </header>
                  {hosts.length > 0 ? (
                    <ul className="terms-hub-list">
                      {hosts.map((h) => {
                        const connecting = busyHost === h.id
                        return (
                          <li key={h.id} className="terms-hub-item">
                            <button
                              type="button"
                              className="terms-hub-row"
                              disabled={busyHost !== null}
                              onClick={() => onConnectHost?.(h)}
                            >
                              <span className="terms-hub-row-main">
                                <span className="terms-hub-row-name">{h.name}</span>
                                <span className="terms-hub-row-sub">
                                  {h.username}@{h.address}
                                  {h.port && h.port !== 22 ? `:${h.port}` : ''}
                                </span>
                              </span>
                              <span className="terms-hub-row-act">
                                <span>{connecting ? t('host.connecting') : t('hosts.connect')}</span>
                                <ChevronRight size={14} aria-hidden="true" />
                              </span>
                            </button>
                          </li>
                        )
                      })}
                    </ul>
                  ) : (
                    <div className="terms-hub-panel-empty">
                      <p className="hint">{emptyLead}</p>
                    </div>
                  )}
                </section>

                {hasDiscovered && (
                  <section className="terms-hub-panel terms-discovered" aria-label={t('terms.discoveredShellsTitle')}>
                    <header className="terms-hub-panel-head">
                      <span className="terms-hub-panel-title">
                        <SquareTerminal size={14} aria-hidden="true" />
                        <span>{t('terms.discoveredShellsTitle')}</span>
                        <span className="terms-hub-panel-count">{discoveredShells.length}</span>
                      </span>
                    </header>
                    <p className="terms-discovered-hint">{formatDiscoveredShellsHint(discoveredShells.length)}</p>
                    <ul className="terms-discovered-list">
                      {discoveredShells.map((sh) => {
                        const key = `${sh.host_id}|${sh.mux_kind}|${sh.socket_path ?? ''}|${sh.session_id ?? sh.session_name}`
                        const label = sh.source_label || `${sh.mux_kind}:${sh.session_name}`
                        const busy = attachingShellKey === key
                        return (
                          <li key={key} className="terms-discovered-item">
                            <div className="terms-discovered-meta">
                              <span className="terms-discovered-host">{sh.host_name}</span>
                              <span className="terms-discovered-source">{label}</span>
                              {sh.panes > 0 && <span className="terms-discovered-panes">{formatDiscoveredShellPanes(sh.panes)}</span>}
                            </div>
                            <button type="button" className="btn btn-sm btn-ghost terms-discovered-btn" disabled={busy} onClick={() => onAttachShell?.(sh)}>
                              {sh.attached_session_id ? t('terms.discoveredShellOpen') : t('terms.discoveredShellAttach')}
                            </button>
                          </li>
                        )
                      })}
                    </ul>
                  </section>
                )}
              </div>
            </div>
          )
        })()}
      </div>
      {wb && <Rail active="terminals" />}
      {wb && <StatusBar />}
    </div>
  )
}

function CloseManyTabsDialog(props: {
  keep: SessionInfo
  initialList: SessionInfo[]
  allTabs: SessionInfo[]
  onApplyClosed: (keep: SessionInfo, succeeded: SessionInfo[]) => void
  onClose: () => void
}) {
  const { keep, initialList, allTabs, onApplyClosed, onClose } = props
  const [pending, setPending] = useState<SessionInfo[]>(initialList)
  const [failures, setFailures] = useState<BatchCloseFailure<SessionInfo>[]>([])
  const [closedCount, setClosedCount] = useState(0)
  const [busy, setBusy] = useState(false)
  const close = () => !busy && onClose()
  const pol = batchClosePolicy(pending)
  const hasFailures = failures.length > 0

  const run = async () => {
    setBusy(true)
    const results = await Promise.allSettled(pending.map((x) => api('DELETE', '/api/sessions/' + x.id)))
    const { succeeded, failed } = partitionBatchCloseResults(pending, results, errorText)
    onApplyClosed(keep, succeeded)
    if (failed.length === 0) {
      onClose()
      return
    }
    setClosedCount((n) => n + succeeded.length)
    setPending(failed.map((f) => f.item))
    setFailures(failed)
    setBusy(false)
  }

  const labelOf = (x: SessionInfo) => (x.host_name ? x.host_name + ' · ' : '') + sessionWhich(x, allTabs)
  const names = formatList(pending.map(labelOf))
  const title = hasFailures ? t('tabs.closeManyPartialTitle') : t(pol.titleKey, { n: pending.length })
  const danger = hasFailures ? true : pol.danger

  return (
    <Dialog
      title={title}
      onClose={close}
      busy={busy}
      icon={danger ? <TriangleAlert size={18} /> : <CircleHelp size={18} />}
      tone={danger ? 'danger' : undefined}
    >
      {hasFailures ? (
        <>
          <p className="lead">
            {closedCount > 0
              ? t('tabs.closeManyPartialSummary', { ok: closedCount, failed: failures.length })
              : failures.length === 1
                ? t('tabs.closeManyFailedSummaryOne')
                : t('tabs.closeManyFailedSummary', { failed: failures.length })}
          </p>
          <ul className="batch-close-failures" role="alert">
            {failures.map(({ item, reason }) => (
              <li key={item.id} className="batch-close-failure-item">
                <span className="batch-close-failure-name">{labelOf(item)}</span>
                <span className="batch-close-failure-reason">{reason}</span>
              </li>
            ))}
          </ul>
        </>
      ) : (
        <p className="lead">{t(pol.bodyKey, { n: pending.length, names })}</p>
      )}
      <div className="dialog-actions">
        <button className="btn" onClick={close} disabled={busy}>
          {hasFailures ? t('common.close') : t('common.cancel')}
        </button>
        <button
          className={'btn ' + (danger ? 'btn-danger' : 'btn-primary')}
          disabled={busy}
          onClick={() => void run()}
        >
          {hasFailures ? t('tabs.retryFailed', { n: pending.length }) : t(pol.confirmKey, { n: pending.length })}
        </button>
      </div>
    </Dialog>
  )
}


