import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import {
  ArrowLeft,
  ArrowLeftRight,
  ArrowRight,
  Bell,
  BookmarkCheck,
  Bot,
  ChevronLeft,
  ChevronRight,
  ChevronsUpDown,
  Columns2,
  Download,
  ExternalLink,
  Eye,
  FileDiff,
  FolderOpen,
  Film,
  Gauge,
  GitBranch,
  Globe,
  History,
  Import,
  KeyRound,
  Keyboard,
  Languages,
  Link2,
  MessageSquare,
  Monitor,
  Moon,
  OctagonX,
  Palette as PaletteIcon,
  PanelLeft,
  PanelRight,
  Pin,
  PinOff,
  Plus,
  RefreshCw,
  RotateCcw,
  RotateCw,
  ScrollText,
  Search,
  Server,
  ServerCog,
  Settings,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  SquareTerminal,
  Sun,
  User,
  Users,
  X,
} from 'lucide-react'
import { api, type Host } from './api'
import { useSession } from './app'
import { getLang, setLang, t, type I18nKey } from './i18n'
import { match, navigate, usePath, useSearch } from './router'
import { copyText, Dialog, keysInUse, useMedia, useToast } from './components/ui'
import { useConnect } from './connect'
import { hasSameWsParent, isPi, knownSession, listAgents, matchQuery, rowTitle, useRunningSessions, type AgentRow } from './terminal/agents'
import { buildAgentAddress, sessionMuxKind } from './terminal/sessionName'
import { rowFailedOf } from './terminal/agentOrder'
import { countBgWork, formatBgRunningNote } from './terminal/sideState'
import { dedupeRowSubtitle, tmuxSingleSubtitle } from './terminal/tmuxRow'
import { keptConvoState, useKeptConvoVersion } from './terminal/conversation'
import { resolveLiveRestartPlan } from './terminal/reviveExited'
import { getCachedWorktreeForDir, getWorktreeCacheVersion, subscribeWorktreeCache } from './terminal/worktreeCache'
import { AgentIcon } from './terminal/agentIcons'
import { askNewAgent } from './terminal/newAgentIntent'
import { buildTerminalNewAgentAsk, NEW_AGENT_KEY } from './terminal/newAgentPolicy'
import { openSettingsModal } from './pages/settingsModal'
import { getClosedTabsCount, OPEN_PICKER, readFront, readTabs, readWorkspace } from './pages/agentTabs'
import { WORKSPACE_CHANGED_EVENT } from './terminal/agentWindow'
import { isDraftTabKey } from './terminal/draftTabPolicy'
import { openInNewTab } from './components/AppLink'
import { applyPrefsPatchWithUndo } from './terminal/SchemePicker'
import { flattenWorkspaceTabs } from './terminal/agentTabPolicy'
import { toggleConvoSidebar } from './terminal/Conversation'
import { getPrefs, setPrefs, usePrefs } from './prefs'
import { isAgentsWorkbenchPath, primaryNavHref } from './routePolicy'
import { useWorkbench } from './workbench'
import {
  CHANGES_PANEL_KEY,
  composing,
  FILES_PANEL_KEY,
  FIND_IN_CONVO_KEY,
  MODEL_PICK_KEY,
  railKeyName,
  SPLIT_TOGGLE_KEY,
  SUBS_OPEN_KEY,
  TAB_NEXT_KEY,
  TAB_PREV_KEY,
  TERM_VIEW_KEY,
} from './terminal/pageKeys'
import {
  agentPaletteStatus,
  applyPalettePrefix,
  capGroupItems,
  clearRecentCommands,
  dispatchPaletteAction,
  filterPaletteAgents,
  highlightMatches,
  initialPaletteSelection,
  isPaletteCommandShortcut,
  isPaletteShortcut,
  moreItemKey,
  noteRecentAgent,
  noteRecentCommand,
  PALETTE_CAPS,
  paletteAriaKeyshortcuts,
  paletteCommandAriaKeyshortcuts,
  paletteCommandShortcutLabel,
  paletteGroupOrder,
  paletteShortcutLabel,
  parsePaletteQuery,
  queuePendingPaletteAction,
  readRecentAgents,
  readRecentCommands,
  resolveActiveAgentTab,
  resolveFocusedAgentKey,
  resolvePaletteContext,
  sortPaletteAgents,
  sortPaletteCommands,
  splitShortcutCaps,
  stepPaletteSelection,
  type PaletteAgentFilter,
  type PaletteContext,
  type PaletteGroup,
  type PalettePrefix,
  type PaletteStatusTone,
} from './paletteLogic'

// The command palette (workbench 11-23, redesigned for compact desktop density):
// one box to go anywhere — an agent by what it is doing, a host to connect to,
// a page, a context-aware command, or a new agent.
// ⌘K / Ctrl+Shift+K opens all-mode; ⌘⇧P / Ctrl+Shift+P opens '>' commands mode.
export const OPEN_PALETTE = 'corral:open-palette'
export const openPalette = (initialQuery?: unknown) => {
  const q = typeof initialQuery === 'string' ? initialQuery : ''
  window.dispatchEvent(new CustomEvent<{ initialQuery?: string }>(OPEN_PALETTE, { detail: { initialQuery: q } }))
}
export const PALETTE_IS_MAC = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)
const mac = PALETTE_IS_MAC
export const PALETTE_KEY = paletteShortcutLabel(PALETTE_IS_MAC)
export const PALETTE_ARIA_KEY = paletteAriaKeyshortcuts(PALETTE_IS_MAC)
export const PALETTE_CMD_KEY = paletteCommandShortcutLabel(PALETTE_IS_MAC)
export const PALETTE_CMD_ARIA_KEY = paletteCommandAriaKeyshortcuts(PALETTE_IS_MAC)

type Group = PaletteGroup

type Item = {
  key: string
  group: Group
  kind?: 'more'
  icon: ReactNode
  title: string
  sub?: string
  branch?: string
  badge?: 'current' | 'open'
  recent?: boolean
  statusLabel?: string
  statusSub?: string
  statusTone?: PaletteStatusTone
  shortcut?: string
  keywords?: string
  contextBoost?: number
  skipRecent?: boolean
  go: () => void
}

const CONTEXT_LABEL_KEYS: Partial<Record<PaletteContext, I18nKey>> = {
  'agent-convo': 'palette.ctx.agentConvo',
  'agents-list': 'palette.ctx.agentsList',
  terminal: 'palette.ctx.terminal',
  hosts: 'palette.ctx.hosts',
  keys: 'palette.ctx.keys',
  subscriptions: 'palette.ctx.subscriptions',
  settings: 'palette.ctx.settings',
  admin: 'palette.ctx.admin',
}

function Highlight({ text, query }: { text: string; query: string }) {
  const segs = highlightMatches(text, query)
  return (
    <>
      {segs.map((s, i) =>
        s.hit ? (
          <mark key={i} className="palette-mark">
            {s.text}
          </mark>
        ) : (
          <span key={i}>{s.text}</span>
        ),
      )}
    </>
  )
}

function ShortcutCaps({ shortcut }: { shortcut: string }) {
  const caps = splitShortcutCaps(shortcut)
  if (!caps.length) return null
  return (
    <span className="palette-kbds" aria-hidden="true">
      {caps.map((cap, idx) => (
        <kbd key={`${cap}-${idx}`} className="palette-kbd">
          {cap}
        </kbd>
      ))}
    </span>
  )
}

export function PaletteHost() {
  const [state, setState] = useState<{ open: boolean; initialQuery: string; seq: number }>({
    open: false,
    initialQuery: '',
    seq: 0,
  })
  const wb = useWorkbench()
  const wbRef = useRef(wb)
  wbRef.current = wb
  const stateRef = useRef(state)
  stateRef.current = state
  // (Kept while closed: a host's connection asks its questions after the palette has gone.)
  const fresh = useConnect((s) => navigate('/t/' + s.id))
  useEffect(() => {
    const onOpen = (e: Event) => {
      const detail = (e as CustomEvent<{ initialQuery?: string }>).detail
      const initialQuery = typeof detail?.initialQuery === 'string' ? detail.initialQuery : ''
      setState((prev) => ({ open: true, initialQuery, seq: prev.seq + 1 }))
    }
    const onKey = (e: KeyboardEvent) => {
      if (!wbRef.current || composing(e)) return
      const isAll = isPaletteShortcut(e, PALETTE_IS_MAC)
      const isCmd = !isAll && isPaletteCommandShortcut(e, PALETTE_IS_MAC)
      if (!isAll && !isCmd) return
      // (Not over another dialog — settings, a form half filled: going somewhere from
      // here would leave it over the page, or drop what was typed. Itself open: toggle.)
      if (!stateRef.current.open && document.documentElement.classList.contains('modal-open')) return
      e.preventDefault()
      e.stopPropagation()
      if (isCmd) {
        setState((prev) => {
          if (prev.open && prev.initialQuery.trimStart().startsWith('>')) {
            return { ...prev, open: false }
          }
          return { open: true, initialQuery: '> ', seq: prev.seq + 1 }
        })
      } else {
        setState((prev) => (prev.open ? { ...prev, open: false } : { open: true, initialQuery: '', seq: prev.seq + 1 }))
      }
    }
    window.addEventListener(OPEN_PALETTE, onOpen)
    window.addEventListener('keydown', onKey, true)
    return () => {
      window.removeEventListener(OPEN_PALETTE, onOpen)
      window.removeEventListener('keydown', onKey, true)
    }
  }, [])
  return (
    <>
      {state.open && (
        <Palette
          initialQuery={state.initialQuery}
          openSeq={state.seq}
          onClose={() => setState((prev) => ({ ...prev, open: false }))}
          onHost={(h) => fresh.connect(h)}
        />
      )}
      {fresh.dialogs}
    </>
  )
}

function Palette({
  initialQuery,
  openSeq,
  onClose,
  onHost,
}: {
  initialQuery: string
  openSeq: number
  onClose: () => void
  onHost: (h: Host) => void
}) {
  const [q, setQ] = useState(initialQuery)
  const [expanded, setExpanded] = useState<Partial<Record<Group, boolean>>>({})
  const [pickedKey, setPickedKey] = useState<string | null>(null)
  const [userMoved, setUserMoved] = useState(false)
  const [recentCmds, setRecentCmds] = useState<Record<string, number>>(() => readRecentCommands())
  const path = usePath()
  const urlSearch = useSearch()
  const { me, boot } = useSession()
  const prefs = usePrefs()
  const toast = useToast()
  const wb = useWorkbench()
  const wide760 = useMedia('(min-width: 760px)')
  const wide900 = useMedia('(min-width: 900px)')
  const phoneSheet = useMedia('(max-width: 599.98px)')
  const coarse = useMedia('(pointer: coarse)')
  const showShortcuts = !coarse || keysInUse()
  const inputRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    setQ(initialQuery)
    const el = inputRef.current
    if (el) {
      el.focus()
      const end = initialQuery.length
      try {
        el.setSelectionRange(end, end)
      } catch {
        /* ignore non-selectable input */
      }
    }
  }, [initialQuery, openSeq])

  // (The agents as the list has them: read now, as the list reads them, while open.)
  const { sessions } = useRunningSessions(true, 5000)
  const keptConvoVer = useKeptConvoVersion()
  const [hosts, setHosts] = useState<Host[] | null>(null)
  const [agentFilters, setAgentFilters] = useState<Set<PaletteAgentFilter>>(() => new Set())
  const [wtVer, setWtVer] = useState(() => getWorktreeCacheVersion())
  useEffect(() => subscribeWorktreeCache(() => setWtVer(getWorktreeCacheVersion())), [])
  useEffect(() => {
    let live = true
    api<Host[]>('GET', '/api/hosts').then(
      (h) => live && setHosts(h),
      () => live && setHosts([]),
    )
    return () => {
      live = false
    }
  }, [])

  const userId = me?.id ?? 0
  const [wsVer, setWsVer] = useState(0)
  useEffect(() => {
    const onWs = () => setWsVer((n) => n + 1)
    window.addEventListener(WORKSPACE_CHANGED_EVENT, onWs)
    return () => window.removeEventListener(WORKSPACE_CHANGED_EVENT, onWs)
  }, [])
  const workspace = useMemo(() => readWorkspace(userId)?.state ?? null, [userId, wsVer])
  const tabs = useMemo(() => (workspace ? flattenWorkspaceTabs(workspace) : (readTabs(userId) ?? [])), [workspace, userId, wsVer])
  const frontTabId = useMemo(() => readFront(), [wsVer])
  const frontTab = useMemo(() => tabs.find((x) => x.id === frontTabId) ?? null, [tabs, frontTabId])
  const hasSplitGroups = (workspace?.groups.length ?? 0) > 1
  const focusedGroupTabs = useMemo(() => {
    if (!workspace) return tabs
    const g = workspace.groups.find((x) => x.id === workspace.focusedGroupId) ?? workspace.groups[0]
    return g?.tabs ?? tabs
  }, [workspace, tabs])
  const hasMultiTabs = tabs.length > 1
  const hasMultiGroupTabs = focusedGroupTabs.length > 1

  const openTabKeys = useMemo(() => {
    const s = new Set<string>()
    for (const tab of tabs) {
      s.add(tab.key)
      if (tab.split) s.add(tab.split)
    }
    return s
  }, [tabs])
  const recentMap = useMemo(() => readRecentAgents(), [])

  const parsed = useMemo(() => parsePaletteQuery(q), [q])
  const search = parsed.query
  const hasQuery = !!search.trim()

  const rows: AgentRow[] = useMemo(() => (sessions ? listAgents(sessions).rows : []), [sessions])

  const currentAgentKey = useMemo(
    () =>
      resolveFocusedAgentKey({
        path,
        search: urlSearch,
        wide760,
        frontTab,
        rows,
      }),
    [path, urlSearch, rows, frontTab, wide760],
  )

  const activeTab = useMemo(
    () => resolveActiveAgentTab(tabs, frontTab, currentAgentKey),
    [tabs, frontTab, currentAgentKey],
  )

  const currentItemKey = currentAgentKey ? 'a ' + currentAgentKey : null
  const currentRow = useMemo(() => (currentAgentKey ? rows.find((r) => r.key === currentAgentKey) ?? null : null), [rows, currentAgentKey])
  const currentWtInfo = useMemo(() => {
    if (!currentRow) return null
    const cached = currentRow.a.cwd ? getCachedWorktreeForDir(currentRow.s.host_id, currentRow.a.cwd, currentRow.s.id) : null
    return {
      mainDir: currentRow.a.worktree?.main || cached?.mainPath || '',
      branch: currentRow.a.worktree?.branch || cached?.branch || '',
    }
  }, [currentRow, wtVer])
  const toggleAgentFilter = (filter: PaletteAgentFilter) => {
    setAgentFilters((prev) => {
      const next = new Set(prev)
      if (next.has(filter)) next.delete(filter)
      else next.add(filter)
      return next
    })
    setUserMoved(false)
    setPickedKey(null)
    inputRef.current?.focus()
  }
  const hasActiveAgentFilters = agentFilters.size > 0 && parsed.mode !== 'commands'
  const showFilterChips = (parsed.mode === 'all' || parsed.mode === 'agents') && rows.length > 0
  const isAgentsPage = isAgentsWorkbenchPath(path, prefs.defaultHome)
  const inAgentConvo = isAgentsPage && (!!currentAgentKey || (wide760 && !!activeTab))
  const context = useMemo(() => resolvePaletteContext({ path, inAgentConvo }), [path, inAgentConvo])
  const contextLabelKey = CONTEXT_LABEL_KEYS[context]
  const termMatch = useMemo(() => match('/t/:id', path), [path])

  // Compute rail shortcut index map matching workbench.tsx Rail order.
  const railShortcut = useMemo(() => {
    const map: Partial<Record<string, string>> = {}
    if (!wb) return map
    const order: string[] = ['agents', 'terminals', 'hosts', 'keys']
    if (boot.recordings) order.push('recordings')
    order.forEach((k, idx) => {
      if (idx < 9) map[k] = railKeyName(idx + 1)
    })
    return map
  }, [wb, boot.recordings])

  const { items, totalByGroup } = useMemo(() => {
    const go = (f: () => void) => () => {
      onClose()
      f()
    }
    const goCmd = (key: string, f: () => void, skipRecent = false) => () => {
      if (!skipRecent) noteRecentCommand(key)
      onClose()
      f()
    }
    const showAgents = parsed.mode === 'all' || parsed.mode === 'agents'
    const showHosts = !hasActiveAgentFilters && (parsed.mode === 'all' || parsed.mode === 'hosts')
    const showCommands = !hasActiveAgentFilters && (parsed.mode === 'all' || parsed.mode === 'commands')
    const caps = parsed.mode === 'all' && !hasActiveAgentFilters ? PALETTE_CAPS.all : PALETTE_CAPS.single

    const allAgents: Item[] = showAgents
      ? filterPaletteAgents(
          sortPaletteAgents(
            rows.map((r) => {
              const cachedWt = r.a.cwd ? getCachedWorktreeForDir(r.s.host_id, r.a.cwd, r.s.id) : null
              const wtBranch = r.a.worktree?.branch || cachedWt?.branch || ''
              const wtMainDir = r.a.worktree?.main || cachedWt?.mainPath || ''
              const isCur = r.key === currentAgentKey
              const isOpen = !isCur && openTabKeys.has(r.key)
              const failedText = rowFailedOf(r, r.status)
              return {
                row: r,
                key: r.key,
                hostId: r.s.host_id,
                cwd: r.a.cwd,
                worktreeMainDir: wtMainDir || undefined,
                wtBranch,
                status: r.status,
                lost: r.lost,
                exitAbnormal: r.a.exit_abnormal,
                failed: failedText,
                unreadDone: r.status === 'done' && !isCur,
                isCurrent: isCur,
                isOpen,
                since: r.a.since,
                recentAt: recentMap[r.key],
                hostName: r.s.host_name,
                ws: r.ws,
              }
            }),
          ),
          hasActiveAgentFilters ? agentFilters : [],
          {
            currentHostId: currentRow?.s.host_id ?? null,
            currentCwd: currentRow?.a.cwd,
            currentWorktreeMainDir: currentWtInfo?.mainDir || undefined,
            openTabKeys,
          },
        )
          .filter(({ row: r, wtBranch, worktreeMainDir }) =>
            matchQuery(
              search,
              rowTitle(r, { sameWsParent: hasSameWsParent(r, rows) }),
              r.s.host_name,
              r.ws,
              r.a.cwd,
              r.a.agent,
              sessionMuxKind(r.s),
              wtBranch,
              worktreeMainDir,
            ),
          )
          .map(({ row: r, wtBranch, failed: failedText, isCurrent: isCur, isOpen }): Item => {
            const bgTasks = r.a.bg_agent_list?.map((x) => ({ kind: 'agent', id: x.id, agent: x.agent, task: x.task, live: true }))
            const bgCmds = r.a.bg_cmds ? { n: r.a.bg_cmds, list: r.a.bg_cmd_list, tasks: r.a.bg_cmd_tasks } : undefined
            const st = agentPaletteStatus({
              status: r.status,
              lost: r.lost,
              reconnecting: r.reconnecting,
              bg: r.bg,
              cmds: bgCmds,
              tasks: bgTasks,
              failed: typeof failedText === 'string' ? failedText : undefined,
            })
            const statusSub = st.hasBg
              ? formatBgRunningNote(countBgWork({ bgN: r.a.bg_n, cmds: bgCmds, tasks: bgTasks }), t, 'convo.status.bg')
              : undefined
            const title = rowTitle(r, { sameWsParent: hasSameWsParent(r, rows) })
            const sub =
              r.s.persistence === 'tmux'
                ? tmuxSingleSubtitle({
                    hostName: r.s.host_name,
                    sessionName: (r.s.meta?.t === 'tmux' ? r.s.meta.session : '') || r.s.mux_session,
                    windowName: r.ws,
                    autoRename: r.wsAutoRename,
                    currentCmd: r.a.current_cmd,
                    title,
                  })
                : dedupeRowSubtitle(title, [r.s.host_name, r.ws && r.ws !== '~' ? r.ws : ''])
            return {
              key: 'a ' + r.key,
              group: 'agents',
              icon: <AgentIcon program={r.a.agent} size={15} bare />,
              title,
              sub,
              branch: wtBranch || undefined,
              badge: isCur ? 'current' : isOpen ? 'open' : undefined,
              statusLabel: st.labelKey ? t(st.labelKey as I18nKey) : undefined,
              statusSub,
              statusTone: st.tone,
              go: go(() => {
                noteRecentAgent(r.key)
                navigate(buildAgentAddress({ s: r.s.id, pane: r.a.pane_id, session: r.s }))
              }),
            }
          })
      : []

    const allHosts: Item[] = showHosts
      ? (hosts ?? [])
          .filter((h) => matchQuery(search, h.name, h.address, h.username))
          .map((h): Item => ({
            key: 'h ' + h.id,
            group: 'hosts',
            icon: <Server size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.connect', { name: h.name }),
            sub: `${h.username}@${h.address}${h.port === 22 ? '' : ':' + h.port}`,
            go: go(() => onHost(h)),
          }))
      : []

    let allCommands: Item[] = []
    if (showCommands) {
      const lang = getLang()
      const nextLang = lang === 'zh-CN' ? 'en' : 'zh-CN'
      const nextLangLabel = nextLang === 'en' ? 'English' : '中文'

      const openNewAgent = (host?: { id: number; name: string }) => {
        const tm = !host ? match('/t/:id', path) : null
        const termSess = tm ? (sessions?.find((x) => x.id === tm.id) ?? knownSession(tm.id)) : null
        const ask = host ? { hostId: host.id, hostName: host.name } : tm ? buildTerminalNewAgentAsk(termSess, tm.id) : undefined
        if (isAgentsPage) {
          askNewAgent(ask)
        } else {
          navigate(primaryNavHref('agents', prefs.defaultHome), false, null, false, () => askNewAgent(ask))
        }
      }

      const muxHosts: { id: number; name: string }[] = []
      const seenMuxHost = new Set<number>()
      for (const s of sessions ?? []) {
        if ((s.persistence === 'herdr' && s.meta?.t === 'herdr' && !s.meta.lost) || s.persistence === 'tmux') {
          if (s.host_id > 0 && !seenMuxHost.has(s.host_id)) {
            seenMuxHost.add(s.host_id)
            muxHosts.push({ id: s.host_id, name: s.host_name })
          }
        }
      }

      const curLink = (() => {
        if (currentRow) {
          return location.origin + buildAgentAddress({ s: currentRow.s.id, pane: currentRow.a.pane_id, session: currentRow.s })
        }
        if (activeTab && isAgentsPage && (!currentAgentKey || activeTab.key === currentAgentKey)) {
          const tabSess = (sessions ?? []).find((x) => x.id === activeTab.s)
          return location.origin + buildAgentAddress({ s: activeTab.s, pane: activeTab.pane, session: tabSess })
        }
        if (path.startsWith('/t/')) return location.origin + path + urlSearch
        return ''
      })()

      const fullTermUrl = (() => {
        if (currentRow) {
          if (currentRow.s.persistence === 'acp') return ''
          const pane = currentRow.a.pane_id
          return `/t/${encodeURIComponent(currentRow.s.id)}${pane ? '?pane=' + encodeURIComponent(pane) : ''}`
        }
        if (activeTab && isAgentsPage && (!currentAgentKey || activeTab.key === currentAgentKey)) {
          const tabSess = (sessions ?? []).find((x) => x.id === activeTab.s)
          if (tabSess?.persistence === 'acp') return ''
          return `/t/${encodeURIComponent(activeTab.s)}${activeTab.pane ? '?pane=' + encodeURIComponent(activeTab.pane) : ''}`
        }
        return ''
      })()

      const catConvo = t('palette.cat.convo')
      const catTab = t('palette.cat.tab')
      const catTerm = t('palette.cat.terminal')
      const catHost = t('palette.cat.host')
      const catKeys = t('palette.cat.keys')
      const catSubs = t('palette.cat.subs')
      const catSettings = t('palette.cat.settings')
      const catNav = t('palette.cat.nav')
      const catView = t('palette.cat.view')
      const catAdmin = t('palette.cat.admin')

      const rawCommands: Item[] = []
      const pushCmd = (c: Omit<Item, 'group' | 'go' | 'recent'> & { run: () => void }) => {
        rawCommands.push({
          ...c,
          group: 'commands',
          recent: !c.skipRecent && (recentCmds[c.key] ?? 0) > 0,
          go: goCmd(c.key, c.run, c.skipRecent),
        })
      }

      // 1. Active agent conversation commands (contextBoost: 0)
      if (inAgentConvo) {
        if (currentRow?.s.persistence !== 'acp') {
          pushCmd({
            key: 'c term-view',
            icon: <SquareTerminal size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.toggleTermView'),
            sub: catConvo,
            shortcut: TERM_VIEW_KEY,
            keywords: 'terminal chat view switch toggle 切换 聊天 终端 视图',
            contextBoost: 0,
            run: () => dispatchPaletteAction({ type: 'toggle-term-view', targetKey: currentAgentKey ?? undefined }),
          })
        }
        pushCmd({
          key: 'c find-convo',
          icon: <Search size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.findInConvo'),
          sub: catConvo,
          shortcut: FIND_IN_CONVO_KEY,
          keywords: 'find search messages conversation 查找 搜索 消息 对话',
          contextBoost: 0,
          run: () => dispatchPaletteAction({ type: 'find-in-convo', targetKey: currentAgentKey ?? undefined }),
        })
        pushCmd({
          key: 'c toggle-dock',
          icon: <PanelRight size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.toggleDock'),
          sub: catConvo,
          keywords: 'dock right panel context auxiliary toggle 辅助 面板 右侧 展开 收起',
          contextBoost: 0,
          run: () => dispatchPaletteAction({ type: 'toggle-dock', targetKey: currentAgentKey ?? undefined }),
        })
        pushCmd({
          key: 'c files',
          icon: <FolderOpen size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.openFiles'),
          sub: catConvo,
          shortcut: FILES_PANEL_KEY,
          keywords: 'files folder explorer dock toggle 文件 面板',
          contextBoost: 0,
          run: () => dispatchPaletteAction({ type: 'open-dock', tab: 'files', toggle: true, targetKey: currentAgentKey ?? undefined }),
        })
        pushCmd({
          key: 'c changes',
          icon: <FileDiff size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.openChanges'),
          sub: catConvo,
          shortcut: CHANGES_PANEL_KEY,
          keywords: 'changes diff git dock toggle 改动 变更 面板',
          contextBoost: 0,
          run: () => dispatchPaletteAction({ type: 'open-dock', tab: 'changes', toggle: true, targetKey: currentAgentKey ?? undefined }),
        })
        pushCmd({
          key: 'c switch-model',
          icon: <Sparkles size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.switchModel'),
          sub: catConvo,
          shortcut: MODEL_PICK_KEY,
          keywords: 'model effort reasoning switch picker 模型 推理 强度 切换',
          contextBoost: 0,
          run: () => dispatchPaletteAction({ type: 'open-model', targetKey: currentAgentKey ?? undefined }),
        })
        const prog = (currentRow?.a.agent ?? '').toLowerCase()
        const supportsMode = !prog || /claude|codex|opencode|agy|antigravity|devin/.test(prog)
        if (supportsMode) {
          pushCmd({
            key: 'c switch-mode',
            icon: <ShieldCheck size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.switchMode'),
            sub: catConvo,
            keywords: 'mode permission auto plan manual execution 执行 模式 权限',
            contextBoost: 0,
            run: () => dispatchPaletteAction({ type: 'open-mode', targetKey: currentAgentKey ?? undefined }),
          })
        }
        pushCmd({
          key: 'c fold-all',
          icon: <ChevronsUpDown size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.foldAll'),
          sub: catConvo,
          shortcut: mac ? 'Ctrl+O' : undefined,
          keywords: 'fold unfold expand collapse steps tools 折叠 展开 步骤 工具',
          contextBoost: 0,
          run: () => dispatchPaletteAction({ type: 'fold-all', targetKey: currentAgentKey ?? undefined }),
        })
        pushCmd({
          key: 'c export-md',
          icon: <Download size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.exportMarkdown'),
          sub: catConvo,
          keywords: 'export markdown md save download conversation 导出 对话',
          contextBoost: 0,
          run: () => dispatchPaletteAction({ type: 'export-markdown', targetKey: currentAgentKey ?? undefined }),
        })
        if (fullTermUrl) {
          pushCmd({
            key: 'c open-full-term',
            icon: <ExternalLink size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.openFullTerminal'),
            sub: catConvo,
            keywords: 'open full terminal page ssh 独立 完整 终端 打开',
            contextBoost: 0,
            run: () => navigate(fullTermUrl),
          })
        }
        if (
          currentRow?.status === 'working' &&
          !currentRow.a.exited &&
          !currentRow.lost &&
          !currentRow.reconnecting &&
          !isPi(currentRow.a.agent)
        ) {
          pushCmd({
            key: 'c interrupt',
            icon: <OctagonX size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.interruptAgent'),
            sub: catConvo,
            keywords: 'interrupt stop cancel abort running agent 中断 停止 智能体',
            contextBoost: 0,
            run: () => dispatchPaletteAction({ type: 'interrupt-agent', targetKey: currentAgentKey ?? undefined }),
          })
        }
        if (currentRow) {
          const kept = keptConvoState(currentRow.s.id, currentRow.a.pane_id)
          const restartPlan = resolveLiveRestartPlan({
            persistence: currentRow.s.persistence,
            pane: currentRow.a.pane_id,
            lost: currentRow.lost,
            reconnecting: currentRow.reconnecting,
            exited: currentRow.a.exited,
            standaloneExited: Boolean(currentRow.s.standalone_exited),
            rawAgent: currentRow.a.agent,
            boundAgent: kept?.bind?.agent,
            rowSession: currentRow.a.session,
            boundSession: kept?.bind?.session,
            noSessionSentinel: '__no_session__',
          })
          if (restartPlan.visible && restartPlan.enabled) {
            pushCmd({
              key: 'c restart-agent',
              icon: <RotateCw size={15} strokeWidth={1.75} aria-hidden="true" />,
              title: t('palette.restartAgent'),
              sub: catConvo,
              keywords: 'restart reload cli upgrade resume agent 重启 刷新 智能体 恢复',
              contextBoost: 0,
              run: () => dispatchPaletteAction({ type: 'restart-agent', targetKey: currentAgentKey ?? undefined }),
            })
          }
        }
        if (curLink) {
          pushCmd({
            key: 'c copylink',
            icon: <Link2 size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.copyLink'),
            sub: catConvo,
            keywords: 'copy link url share 复制 链接 会话',
            contextBoost: 0,
            run: () => void copyText(curLink).then((ok) => toast(ok ? t('tabs.menu.copied') : curLink)),
          })
        }
        if (currentRow && currentRow.s.host_id > 0) {
          pushCmd({
            key: 'c new-here',
            icon: <Plus size={15} aria-hidden="true" />,
            title: t('palette.newAgentHere'),
            sub: currentRow.s.host_name,
            keywords: `new agent current workspace host ${currentRow.s.host_name} 新建 当前 工作区 主机 智能体`,
            contextBoost: 0,
            run: () => openNewAgent({ id: currentRow.s.host_id, name: currentRow.s.host_name }),
          })
        }
        pushCmd({
          key: 'c keys-help',
          icon: <Keyboard size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.showShortcuts'),
          sub: catConvo,
          shortcut: '?',
          keywords: 'keyboard shortcuts hotkeys help cheatsheet 快捷键 帮助 速查',
          contextBoost: 1,
          run: () => dispatchPaletteAction({ type: 'open-keys-help', targetKey: currentAgentKey ?? undefined }),
        })

        // 2. Tab & split workspace commands (contextBoost: 1)
        if (wide760 && activeTab) {
          pushCmd({
            key: 'c split-toggle',
            icon: <Columns2 size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t(hasSplitGroups ? 'palette.closeSplit' : 'palette.splitRight'),
            sub: catTab,
            shortcut: SPLIT_TOGGLE_KEY,
            keywords: 'split right close unsplit editor group 分屏 向右 关闭',
            contextBoost: 1,
            run: () => dispatchPaletteAction({ type: 'toggle-split', tabId: activeTab.id }),
          })
          if (hasMultiGroupTabs) {
            pushCmd({
              key: 'c prev-tab',
              icon: <ChevronLeft size={15} strokeWidth={1.75} aria-hidden="true" />,
              title: t('palette.prevTab'),
              sub: catTab,
              shortcut: TAB_PREV_KEY,
              keywords: 'previous tab switch left 上一个 切换 标签',
              contextBoost: 1,
              run: () => dispatchPaletteAction({ type: 'step-tab', dir: -1 }),
            })
            pushCmd({
              key: 'c next-tab',
              icon: <ChevronRight size={15} strokeWidth={1.75} aria-hidden="true" />,
              title: t('palette.nextTab'),
              sub: catTab,
              shortcut: TAB_NEXT_KEY,
              keywords: 'next tab switch right 下一个 切换 标签',
              contextBoost: 1,
              run: () => dispatchPaletteAction({ type: 'step-tab', dir: 1 }),
            })
          }
          if (hasSplitGroups) {
            pushCmd({
              key: 'c focus-other-split',
              icon: <ArrowLeftRight size={15} strokeWidth={1.75} aria-hidden="true" />,
              title: t('palette.focusOtherSplit'),
              sub: catTab,
              keywords: 'focus other split group pane 切换 焦点 分屏',
              contextBoost: 1,
              run: () => dispatchPaletteAction({ type: 'focus-other-split' }),
            })
          }
          if (activeTab.preview) {
            pushCmd({
              key: 'c keeptab',
              icon: <BookmarkCheck size={15} strokeWidth={1.75} aria-hidden="true" />,
              title: t('agentTabs.pin'),
              sub: catTab,
              keywords: 'keep tab open preview promote 保持 打开 预览 标签',
              contextBoost: 1,
              run: () =>
                dispatchPaletteAction({
                  type: 'keep-tab-open',
                  tabId: activeTab.id,
                  targetKey: currentAgentKey ?? undefined,
                }),
            })
          }
          if (!isDraftTabKey(activeTab.key)) {
            const isPinnedTab = Boolean(activeTab.pinned)
            pushCmd({
              key: 'c pintab',
              icon: isPinnedTab ? <PinOff size={15} strokeWidth={1.75} aria-hidden="true" /> : <Pin size={15} strokeWidth={1.75} aria-hidden="true" />,
              title: t(isPinnedTab ? 'palette.unpinTab' : 'palette.pinTab'),
              sub: catTab,
              keywords: 'pin unpin tab 固定 取消固定 标签',
              contextBoost: 1,
              run: () =>
                dispatchPaletteAction({
                  type: isPinnedTab ? 'unpin-tab' : 'pin-tab',
                  tabId: activeTab.id,
                  targetKey: currentAgentKey ?? undefined,
                }),
            })
          }
          pushCmd({
            key: 'c closetab',
            icon: <X size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.closeTab'),
            sub: catTab,
            keywords: 'close tab 关闭 当前 标签',
            contextBoost: 1,
            run: () =>
              dispatchPaletteAction({
                type: 'close-tab',
                tabId: activeTab.id,
                targetKey: currentAgentKey ?? undefined,
              }),
          })
          if (!isDraftTabKey(activeTab.key)) {
            pushCmd({
              key: 'c move-tab-new-window',
              icon: <ExternalLink size={15} strokeWidth={1.75} aria-hidden="true" />,
              title: t('palette.moveTabToNewWindow'),
              sub: catTab,
              keywords: 'move tab new window detach popout 移到 移动 当前 标签 新窗口',
              contextBoost: 1,
              run: () =>
                dispatchPaletteAction({
                  type: 'move-tab-to-new-window',
                  tabId: activeTab.id,
                  targetKey: currentAgentKey ?? undefined,
                }),
            })
          }
          if (hasMultiTabs) {
            pushCmd({
              key: 'c close-other-tabs',
              icon: <X size={15} strokeWidth={1.75} aria-hidden="true" />,
              title: t('palette.closeOtherTabs'),
              sub: catTab,
              keywords: 'close other tabs 关闭 其他 标签',
              contextBoost: 1,
              run: () =>
                dispatchPaletteAction({
                  type: 'close-other-tabs',
                  tabId: activeTab.id,
                  targetKey: currentAgentKey ?? undefined,
                }),
            })
          }
        }
      }

      // 3. Full terminal page commands (/t/:id or /t)
      if (context === 'terminal') {
        pushCmd({
          key: 'c term-to-agents',
          icon: <ArrowLeft size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.returnToAgents'),
          sub: catTerm,
          shortcut: railShortcut.agents,
          keywords: 'return agents chat conversations 返回 智能体 对话',
          contextBoost: 0,
          run: () => navigate('/agents'),
        })
        if (termMatch) {
          pushCmd({
            key: 'c term-files',
            icon: <FolderOpen size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.termFiles'),
            sub: catTerm,
            keywords: 'files host explorer upload download 主机 文件 管理器',
            contextBoost: 0,
            run: () => dispatchPaletteAction({ type: 'term-files' }),
          })
          if (boot.forwarding) {
            pushCmd({
              key: 'c term-ports',
              icon: <Globe size={15} strokeWidth={1.75} aria-hidden="true" />,
              title: t('palette.termPorts'),
              sub: catTerm,
              keywords: 'port forwards tunnel 端口 转发',
              contextBoost: 0,
              run: () => dispatchPaletteAction({ type: 'term-ports' }),
            })
          }
          pushCmd({
            key: 'c term-appearance',
            icon: <PaletteIcon size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.termAppearance'),
            sub: catTerm,
            keywords: 'terminal theme scheme appearance font size 终端 外观 配色 字号',
            contextBoost: 0,
            run: () => dispatchPaletteAction({ type: 'term-appearance' }),
          })
          pushCmd({
            key: 'c term-shortcuts',
            icon: <Keyboard size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.termShortcuts'),
            sub: catTerm,
            keywords: 'terminal shortcuts keys help 终端 快捷键 说明',
            contextBoost: 0,
            run: () => dispatchPaletteAction({ type: 'term-shortcuts' }),
          })
          pushCmd({
            key: 'c term-new',
            icon: <Plus size={15} aria-hidden="true" />,
            title: t('palette.termNewSession'),
            sub: catTerm,
            keywords: 'new terminal session connect 新建 终端 会话',
            contextBoost: 0,
            run: () => dispatchPaletteAction({ type: 'term-new' }),
          })
        }
        if (curLink) {
          pushCmd({
            key: 'c copylink',
            icon: <Link2 size={15} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.copyLink'),
            sub: catTerm,
            keywords: 'copy link url share terminal 复制 链接 终端',
            contextBoost: 0,
            run: () => void copyText(curLink).then((ok) => toast(ok ? t('tabs.menu.copied') : curLink)),
          })
        }
      }

      // 4. Global & context-boosted core commands
      pushCmd({
        key: 'c wb-inbox',
        icon: <Bot size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.switchToInbox'),
        sub: catView,
        badge: prefs.sidebarView === 'inbox' ? 'current' : undefined,
        keywords: 'focus inbox view switch 聚焦 收件箱 视图 切换',
        contextBoost: context === 'agents-list' || context === 'agent-convo' ? 0 : 1,
        run: () => {
          setPrefs({ sidebarView: 'inbox' })
          if (!isAgentsPage) navigate(primaryNavHref('agents', getPrefs().defaultHome))
        },
      })
      pushCmd({
        key: 'c wb-tree',
        icon: <Server size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.switchToTree'),
        sub: catView,
        badge: prefs.sidebarView !== 'inbox' ? 'current' : undefined,
        keywords: 'host project tree view switch 主机 项目树 视图 切换',
        contextBoost: context === 'agents-list' || context === 'agent-convo' ? 0 : 1,
        run: () => {
          setPrefs({ sidebarView: 'tree' })
          if (!isAgentsPage) navigate(primaryNavHref('agents', getPrefs().defaultHome))
        },
      })
      pushCmd({
        key: 'c wb-draft-tab',
        icon: <Plus size={15} aria-hidden="true" />,
        title: t('palette.newDraftTab'),
        sub: catConvo,
        keywords: 'new blank conversation draft tab 新建 空白 对话 标签',
        contextBoost: context === 'agents-list' || context === 'agent-convo' ? 0 : 1,
        run: () => {
          if (isAgentsPage) {
            dispatchPaletteAction({ type: 'open-draft-tab' })
          } else {
            navigate(primaryNavHref('agents', getPrefs().defaultHome), false, null, false, () =>
              queuePendingPaletteAction({ type: 'open-draft-tab' }),
            )
          }
        },
      })
      pushCmd({
        key: 'c new',
        icon: <Plus size={15} aria-hidden="true" />,
        title: t('palette.newAgent'),
        sub: catConvo,
        shortcut: NEW_AGENT_KEY,
        keywords: 'new agent create 新建 智能体',
        contextBoost: context === 'agents-list' || context === 'terminal' ? 0 : 1,
        run: () => openNewAgent(),
      })
      pushCmd({
        key: 'c new-window',
        icon: <ExternalLink size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.newWindow'),
        sub: catTab,
        keywords: 'new window open separate workspace 新建 窗口 新窗口',
        contextBoost: isAgentsPage ? 1 : 2,
        run: () => openInNewTab(location.origin + '/agents?new_win=1'),
      })

      if (isAgentsPage && wide760) {
        pushCmd({
          key: 'c recent-tabs',
          icon: <History size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.recentTabs'),
          sub: catTab,
          shortcut: mac ? '⌥Q' : 'Alt+Q',
          keywords: 'recent tabs switch mru history 最近 标签 切换',
          contextBoost: 1,
          run: () => dispatchPaletteAction({ type: 'recent-tabs' }),
        })
      }

      if (isAgentsPage && wide760 && getClosedTabsCount() > 0) {
        pushCmd({
          key: 'c reopen-closed-tab',
          icon: <RotateCcw size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('tabs.reopenClosed'),
          sub: catTab,
          shortcut: mac ? '⌘⇧T' : 'Ctrl+Shift+T',
          keywords: 'reopen closed tab undo restore 恢复 重新打开 关闭 标签',
          contextBoost: 1,
          run: () => dispatchPaletteAction({ type: 'reopen-closed-tab' }),
        })
      }

      if (isAgentsPage) {
        pushCmd({
          key: 'c quick-switch',
          icon: <ArrowRight size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.quickSwitchAgent'),
          sub: catConvo,
          shortcut: mac ? '⌘P' : 'Ctrl+P',
          keywords: 'quick switch filter agent pick 快速 切换 筛选 智能体',
          contextBoost: 1,
          run: () => window.dispatchEvent(new Event(OPEN_PICKER)),
        })
      }

      if (isAgentsPage && wide900) {
        pushCmd({
          key: 'c sidebar',
          icon: <PanelLeft size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.toggleSidebar'),
          sub: catConvo,
          shortcut: mac ? '⌘B' : 'Ctrl+B',
          keywords: 'sidebar fold toggle list 侧栏 侧边栏 列表',
          contextBoost: 1,
          run: () => toggleConvoSidebar(),
        })
      }

      // Hosts / Keys / Subscriptions commands
      pushCmd({
        key: 'c add-host',
        icon: <Plus size={15} aria-hidden="true" />,
        title: t('palette.addHost'),
        sub: catHost,
        keywords: 'add new host server ssh 添加 新建 主机',
        contextBoost: context === 'hosts' ? 0 : 2,
        run: () => navigate('/hosts/new'),
      })

      pushCmd({
        key: 'c new-key',
        icon: <KeyRound size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.newKey'),
        sub: catKeys,
        keywords: 'new generate ssh key credential 新建 生成 密钥',
        contextBoost: context === 'keys' ? 0 : 2,
        run: () => {
          if (path === '/keys') queuePendingPaletteAction({ type: 'keys-generate' })
          else navigate('/keys', false, null, false, () => queuePendingPaletteAction({ type: 'keys-generate' }))
        },
      })

      pushCmd({
        key: 'c import-key',
        icon: <Import size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.importKey'),
        sub: catKeys,
        keywords: 'import ssh key credential private 导入 密钥',
        contextBoost: context === 'keys' ? 0 : 2,
        run: () => {
          if (path === '/keys') queuePendingPaletteAction({ type: 'keys-import' })
          else navigate('/keys', false, null, false, () => queuePendingPaletteAction({ type: 'keys-import' }))
        },
      })

      pushCmd({
        key: 'c subscriptions',
        icon: <Gauge size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.subscriptions'),
        sub: catSubs,
        shortcut: SUBS_OPEN_KEY,
        keywords: 'subscriptions quota usage plan 订阅 额度 用量',
        contextBoost: context === 'subscriptions' ? 0 : 2,
        run: () => openSettingsModal('subscriptions'),
      })

      pushCmd({
        key: 'c refresh-subs',
        icon: <RefreshCw size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.refreshSubs'),
        sub: catSubs,
        keywords: 'refresh all subscriptions quota sync 刷新 全部 订阅 用量',
        contextBoost: context === 'subscriptions' || context === 'settings' ? 0 : 2,
        run: () => {
          if (path !== '/subscriptions') openSettingsModal('subscriptions')
          queuePendingPaletteAction({ type: 'subs-refresh-all' })
        },
      })

      if (context === 'subscriptions') {
        pushCmd({
          key: 'c toggle-hidden-subs',
          icon: <Eye size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.toggleHiddenSubs'),
          sub: catSubs,
          keywords: 'hidden subscriptions show hide fold 显示 折叠 隐藏 订阅',
          contextBoost: 0,
          run: () => dispatchPaletteAction({ type: 'subs-toggle-hidden' }),
        })
      }

      if (!inAgentConvo) {
        pushCmd({
          key: 'c show-shortcuts',
          icon: <Keyboard size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.showShortcuts'),
          sub: catSettings,
          keywords: 'keyboard shortcuts hotkeys help cheatsheet 快捷键 帮助 速查',
          contextBoost: context === 'settings' ? 0 : 2,
          run: () => openSettingsModal('general', 'shortcuts'),
        })
      }

      // Theme & language
      pushCmd({
        key: 'c theme-light',
        icon: <Sun size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.themeLight'),
        sub: catView,
        badge: prefs.theme === 'light' ? 'current' : undefined,
        keywords: 'theme light appearance 主题 浅色 外观',
        contextBoost: 2,
        run: () => applyPrefsPatchWithUndo({ theme: 'light' }, t('theme.switchedToast', { name: t('settings.themeLight') }), toast),
      })
      pushCmd({
        key: 'c theme-dark',
        icon: <Moon size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.themeDark'),
        sub: catView,
        badge: prefs.theme === 'dark' ? 'current' : undefined,
        keywords: 'theme dark appearance 主题 深色 暗色 外观',
        contextBoost: 2,
        run: () => applyPrefsPatchWithUndo({ theme: 'dark' }, t('theme.switchedToast', { name: t('settings.themeDark') }), toast),
      })
      pushCmd({
        key: 'c theme-system',
        icon: <Monitor size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.themeSystem'),
        sub: catView,
        badge: prefs.theme === 'system' ? 'current' : undefined,
        keywords: 'theme system auto appearance 主题 跟随系统 自动 外观',
        contextBoost: 2,
        run: () => applyPrefsPatchWithUndo({ theme: 'system' }, t('theme.switchedToast', { name: t('settings.themeSystem') }), toast),
      })
      pushCmd({
        key: 'c lang',
        icon: <Languages size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.switchLang', { lang: nextLangLabel }),
        sub: catView,
        keywords: 'language lang locale chinese english 切换 语言 中文 英文',
        contextBoost: 2,
        run: () => setLang(nextLang),
      })

      // Main page navigation
      pushCmd({
        key: 'c agents',
        icon: <Bot size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.toAgents'),
        sub: catNav,
        shortcut: railShortcut.agents,
        keywords: 'agents conversations 智能体 对话',
        contextBoost: 2,
        run: () => navigate(primaryNavHref('agents', getPrefs().defaultHome)),
      })
      if (wide760) {
        pushCmd({
          key: 'c terms',
          icon: <SquareTerminal size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.toTerminals'),
          sub: catNav,
          shortcut: railShortcut.terminals,
          keywords: 'terminals ssh shell 终端',
          contextBoost: 2,
          run: () => navigate('/t'),
        })
      }
      pushCmd({
        key: 'c hosts',
        icon: <Server size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.toHosts'),
        sub: catNav,
        shortcut: railShortcut.hosts,
        keywords: 'hosts servers 主机',
        contextBoost: 2,
        run: () => navigate('/hosts'),
      })
      pushCmd({
        key: 'c keys',
        icon: <KeyRound size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.toKeys'),
        sub: catNav,
        shortcut: railShortcut.keys,
        keywords: 'keys ssh 密钥',
        contextBoost: 2,
        run: () => navigate('/keys'),
      })
      if (boot.recordings) {
        pushCmd({
          key: 'c recordings',
          icon: <Film size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.toRecordings'),
          sub: catNav,
          shortcut: railShortcut.recordings,
          keywords: 'recordings replay 录像 回放',
          contextBoost: 2,
          run: () => navigate('/recordings'),
        })
      }

      // Settings direct entry + subpages
      pushCmd({
        key: 'c settings',
        icon: <Settings size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.settings'),
        sub: catSettings,
        shortcut: mac ? '⌘,' : 'Ctrl+,',
        keywords: 'settings preferences 设置 偏好',
        contextBoost: context === 'settings' ? 0 : 2,
        run: () => openSettingsModal(),
      })

      const settingsBoost = context === 'settings' ? 0 : 3
      pushCmd({
        key: 'c settings-general',
        icon: <SlidersHorizontal size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.settingsGeneral'),
        sub: catSettings,
        keywords: 'settings general appearance language 常规 设置 外观 语言',
        contextBoost: settingsBoost,
        run: () => openSettingsModal('general'),
      })
      pushCmd({
        key: 'c settings-chat',
        icon: <MessageSquare size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.settingsChat'),
        sub: catSettings,
        keywords: 'settings chat voice speech dictation sidebar 聊天 语音 输入 对话 设置',
        contextBoost: settingsBoost,
        run: () => openSettingsModal('chat'),
      })
      pushCmd({
        key: 'c settings-notifications',
        icon: <Bell size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.settingsNotifications'),
        sub: catSettings,
        keywords: 'settings notifications sound chime push webhook 通知 声音 推送 提醒 设置',
        contextBoost: settingsBoost,
        run: () => openSettingsModal('notifications'),
      })
      pushCmd({
        key: 'c settings-terminal',
        icon: <SquareTerminal size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.settingsTerminal'),
        sub: catSettings,
        keywords: 'settings terminal appearance theme font size webgl 终端 外观 配色 字号 设置',
        contextBoost: context === 'terminal' ? 1 : settingsBoost,
        run: () => openSettingsModal('terminal'),
      })
      pushCmd({
        key: 'c settings-touch',
        icon: <Keyboard size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.settingsTouch'),
        sub: catSettings,
        keywords: 'settings touch keybar custom keys macro 触控 快捷栏 按键栏 设置',
        contextBoost: settingsBoost,
        run: () => openSettingsModal('touch'),
      })
      pushCmd({
        key: 'c settings-account',
        icon: <User size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.settingsAccount'),
        sub: catSettings,
        keywords: 'settings account security 2fa totp password token pat 账号 安全 两步验证 访问令牌 设置',
        contextBoost: settingsBoost,
        run: () => openSettingsModal('account'),
      })
      pushCmd({
        key: 'c settings-shortcuts',
        icon: <Keyboard size={15} strokeWidth={1.75} aria-hidden="true" />,
        title: t('palette.settingsShortcuts'),
        sub: catSettings,
        keywords: 'settings keyboard shortcuts hotkeys 快捷键 一览 热键 设置',
        contextBoost: settingsBoost,
        run: () => openSettingsModal('general', 'shortcuts'),
      })

      // Admin commands (keys and keywords preserved for contract compatibility)
      if (me?.role === 'admin') {
        const adminBoost = context === 'admin' ? 0 : 3
        pushCmd({
          key: 'c admin-users',
          icon: <Users size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.adminUsers'),
          sub: catAdmin,
          keywords: 'admin users accounts 管理 用户 用户管理 账号',
          contextBoost: adminBoost,
          run: () => navigate('/admin/users'),
        })
        pushCmd({
          key: 'c admin-audit',
          icon: <ScrollText size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.adminAudit'),
          sub: catAdmin,
          keywords: 'admin audit logs 管理 审计 日志',
          contextBoost: adminBoost,
          run: () => navigate('/admin/audit'),
        })
        pushCmd({
          key: 'c admin-settings',
          icon: <ServerCog size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.adminSettings'),
          sub: catAdmin,
          keywords: 'admin system settings config 管理 系统设置',
          contextBoost: adminBoost,
          run: () => openSettingsModal('sysconf'),
        })
      }

      // Per-host generated commands
      const hostCmdBoost = context === 'hosts' ? 1 : 3
      for (const h of muxHosts) {
        pushCmd({
          key: 'c new-host-' + h.id,
          icon: <Plus size={15} aria-hidden="true" />,
          title: t('palette.newAgentOn', { name: h.name }),
          sub: catHost,
          keywords: `new agent host ${h.name} 新建 智能体 主机`,
          contextBoost: hostCmdBoost,
          run: () => openNewAgent(h),
        })
      }
      for (const h of hosts ?? []) {
        pushCmd({
          key: 'c term-host-' + h.id,
          icon: <SquareTerminal size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.openTerminalOn', { name: h.name }),
          sub: `${h.username}@${h.address}${h.port === 22 ? '' : ':' + h.port}`,
          keywords: `terminal ssh connect host ${h.name} ${h.address} 终端 打开 主机`,
          contextBoost: hostCmdBoost,
          run: () => onHost(h),
        })
      }

      // Clear MRU history command (only when history is non-empty)
      if (Object.keys(recentCmds).length > 0) {
        pushCmd({
          key: 'c clear-recent',
          icon: <History size={15} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.clearRecent'),
          sub: catSettings,
          keywords: 'clear reset recent history commands mru 清除 最近 使用 历史 命令',
          contextBoost: 4,
          skipRecent: true,
          run: () => {
            clearRecentCommands()
            setRecentCmds({})
            toast(t('palette.recentCleared'))
          },
        })
      }

      const filteredCommands = rawCommands.filter((c) => matchQuery(search, c.title, c.sub, c.keywords))
      allCommands = sortPaletteCommands(filteredCommands, {
        recent: recentCmds,
        context,
        hasQuery,
        query: search,
      })
    }

    const cappedByGroup: Record<Group, { shown: Item[]; more: number; firstMore: Item | null }> = {
      agents: capGroupItems(allAgents, caps.agents, !!expanded.agents),
      hosts: capGroupItems(allHosts, caps.hosts, !!expanded.hosts),
      commands: capGroupItems(allCommands, caps.commands, !!expanded.commands),
    }

    const withMore = (group: Group, capped: { shown: Item[]; more: number; firstMore: Item | null }): Item[] => {
      if (capped.more <= 0) return capped.shown
      const nextKey = capped.firstMore?.key ?? null
      return [
        ...capped.shown,
        {
          key: moreItemKey(group),
          group,
          kind: 'more',
          icon: null,
          title: t('palette.more', { n: capped.more }),
          go: () => {
            setExpanded((prev) => ({ ...prev, [group]: true }))
            if (nextKey) {
              setUserMoved(true)
              setPickedKey(nextKey)
            }
            inputRef.current?.focus()
          },
        },
      ]
    }

    const groupOrder = parsed.mode === 'all' ? paletteGroupOrder(context, hasQuery) : (['agents', 'hosts', 'commands'] as const)
    const orderedItems = groupOrder.flatMap((g) => withMore(g, cappedByGroup[g]))

    return {
      items: orderedItems,
      totalByGroup: {
        agents: allAgents.length,
        hosts: allHosts.length,
        commands: allCommands.length,
      } satisfies Record<Group, number>,
    }
  }, [
    sessions,
    keptConvoVer,
    hosts,
    rows,
    parsed.mode,
    search,
    hasQuery,
    path,
    urlSearch,
    termMatch,
    context,
    onClose,
    onHost,
    recentMap,
    recentCmds,
    currentAgentKey,
    currentRow,
    currentWtInfo,
    agentFilters,
    hasActiveAgentFilters,
    wtVer,
    openTabKeys,
    inAgentConvo,
    wide760,
    wide900,
    activeTab,
    hasSplitGroups,
    hasMultiTabs,
    hasMultiGroupTabs,
    wsVer,
    prefs.theme,
    prefs.sidebarView,
    railShortcut,
    boot.recordings,
    boot.forwarding,
    me?.role,
    expanded,
    toast,
  ])

  const itemKeys = useMemo(() => items.map((x) => x.key), [items])

  const sel = useMemo(() => {
    if (!items.length) return -1
    if (userMoved && pickedKey) {
      const idx = itemKeys.indexOf(pickedKey)
      if (idx >= 0) return idx
    }
    return initialPaletteSelection(itemKeys, currentItemKey, {
      hasQuery,
      mode: parsed.mode,
    })
  }, [items.length, userMoved, pickedKey, itemKeys, currentItemKey, hasQuery, parsed.mode])

  useEffect(() => {
    setUserMoved(false)
    setPickedKey(null)
    setExpanded({})
  }, [q])

  useEffect(() => {
    if (sel < 0) return
    listRef.current?.querySelector<HTMLElement>('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' })
  }, [sel])

  const onKey = (e: React.KeyboardEvent) => {
    if (composing(e.nativeEvent)) return // (an input method's Enter takes its word, not a row)
    if (e.key === 'Tab') {
      e.preventDefault()
      return
    }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      if (!items.length) return
      const next = stepPaletteSelection(itemKeys, sel, currentItemKey, e.key === 'ArrowDown' ? 1 : -1)
      if (next >= 0) {
        setUserMoved(true)
        setPickedKey(itemKeys[next])
      }
    } else if (e.key === 'Enter') {
      e.preventDefault()
      if (sel >= 0) items[sel]?.go()
    }
  }

  const togglePrefix = (prefix: Exclude<PalettePrefix, ''>) => {
    setQ((cur) => applyPalettePrefix(cur, prefix))
    inputRef.current?.focus()
  }

  const heads: Record<Group, string> = {
    agents: t('palette.agents'),
    hosts: t('palette.hosts'),
    commands: t('palette.commands'),
  }

  const loading =
    (sessions === null && (parsed.mode === 'all' || parsed.mode === 'agents')) ||
    (hosts === null && (parsed.mode === 'all' || parsed.mode === 'hosts'))

  const emptyBlock = (() => {
    if (loading) {
      return (
        <div className="palette-empty">
          <p className="palette-empty-title">{t('common.loading')}</p>
        </div>
      )
    }
    if (hasActiveAgentFilters) {
      return (
        <div className="palette-empty">
          <p className="palette-empty-title">{t('palette.noneFiltered')}</p>
          <p className="palette-empty-hint">{t('palette.noneFilteredHint')}</p>
          <button
            type="button"
            className="btn palette-filter-reset"
            onClick={() => {
              setAgentFilters(new Set())
              inputRef.current?.focus()
            }}
          >
            {t('palette.filterClear')}
          </button>
        </div>
      )
    }
    if (search.trim()) {
      return (
        <div className="palette-empty">
          <p className="palette-empty-title">{t('palette.noneQuery', { q: search.trim() })}</p>
          <p className="palette-empty-hint">{t('palette.noneHint')}</p>
        </div>
      )
    }
    if (parsed.mode === 'agents') {
      return (
        <div className="palette-empty">
          <p className="palette-empty-title">{t('palette.noneAgents')}</p>
          <p className="palette-empty-hint">{t('palette.noneAgentsHint')}</p>
        </div>
      )
    }
    if (parsed.mode === 'hosts') {
      return (
        <div className="palette-empty">
          <p className="palette-empty-title">{t('palette.noneHosts')}</p>
          <p className="palette-empty-hint">{t('palette.noneHostsHint')}</p>
        </div>
      )
    }
    return (
      <div className="palette-empty">
        <p className="palette-empty-title">{t('palette.none')}</p>
        <p className="palette-empty-hint">{t('palette.noneHint')}</p>
      </div>
    )
  })()

  const modes: { prefix: Exclude<PalettePrefix, ''>; label: string }[] = [
    { prefix: '>', label: t('palette.modeCommands') },
    { prefix: '@', label: t('palette.modeHosts') },
    { prefix: '#', label: t('palette.modeAgents') },
  ]

  return (
    <Dialog title={t('palette.title')} onClose={onClose} sheet={phoneSheet} hideTitle pinFocus='[role="combobox"]' className="palette">
      <div className="palette-search">
        <Search size={15} className="palette-search-ic" aria-hidden="true" />
        {/* (Focused by the dialog's trap, which first notes where the focus was, to give it back.) */}
        <input
          ref={inputRef}
          value={q}
          onChange={(e) => setQ(e.target.value)}
          onKeyDown={onKey}
          placeholder={t('palette.placeholder')}
          aria-label={t('palette.placeholder')}
          role="combobox"
          aria-expanded="true"
          aria-controls="palette-list"
          aria-activedescendant={sel >= 0 && items[sel] ? 'pal-' + sel : undefined}
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
        />
        {q && (
          <button
            type="button"
            className="palette-clear"
            tabIndex={-1}
            aria-label={t('common.clearSearch')}
            onClick={() => {
              setQ('')
              inputRef.current?.focus()
            }}
          >
            <X size={13} aria-hidden="true" />
          </button>
        )}
        {showShortcuts && !phoneSheet ? (
          <kbd className="palette-esc">Esc</kbd>
        ) : (
          <button type="button" className="palette-close-btn" tabIndex={-1} onClick={onClose} aria-label={t('common.close')}>
            {t('common.close')}
          </button>
        )}
      </div>
      <div className="palette-modes" role="group" aria-label={t('palette.modeHint')}>
        <div className="palette-mode-track">
          {modes.map((m) => {
            const active = parsed.prefix === m.prefix
            return (
              <button
                key={m.prefix}
                type="button"
                tabIndex={-1}
                className={'palette-mode' + (active ? ' is-active' : '')}
                aria-pressed={active}
                onClick={() => togglePrefix(m.prefix)}
              >
                <span className="palette-mode-sig" aria-hidden="true">
                  {m.prefix}
                </span>
                <span>{m.label}</span>
              </button>
            )
          })}
        </div>
        {contextLabelKey && <span className="palette-ctx">{t(contextLabelKey)}</span>}
      </div>
      {showFilterChips && (
        <div className="palette-filter-chips" role="group" aria-label={t('palette.filterAria')}>
          {(
            [
              { id: 'host', label: t('palette.filterHost'), disabled: !(currentRow && currentRow.s.host_id > 0) },
              { id: 'project', label: t('palette.filterProject'), disabled: !currentRow?.a.cwd },
              { id: 'needs', label: t('palette.filterNeeds'), disabled: false },
              { id: 'open', label: t('palette.filterOpen'), disabled: false },
            ] as const
          ).map((chip) => {
            const active = agentFilters.has(chip.id)
            return (
              <button
                key={chip.id}
                type="button"
                tabIndex={-1}
                disabled={chip.disabled && !active}
                className={'palette-filter-chip' + (active ? ' is-active' : '')}
                aria-pressed={active}
                onClick={() => toggleAgentFilter(chip.id)}
              >
                {chip.label}
              </button>
            )
          })}
          {agentFilters.size > 0 && (
            <button
              type="button"
              tabIndex={-1}
              className="palette-filter-clear"
              onClick={() => {
                setAgentFilters(new Set())
                inputRef.current?.focus()
              }}
            >
              {t('palette.filterClear')}
            </button>
          )}
        </div>
      )}
      <div className="palette-list" id="palette-list" role="listbox" ref={listRef} aria-label={t('palette.title')}>
        {!items.length && emptyBlock}
        {items.map((it, i) => {
          const isGroupStart = i === 0 || items[i - 1].group !== it.group
          return (
            <div key={it.key} className="palette-group-item">
              {isGroupStart && (
                <div className={'palette-head' + (i > 0 ? ' is-next' : '')} aria-hidden="true">
                  <span>{heads[it.group]}</span>
                  <span className="palette-head-count">{totalByGroup[it.group]}</span>
                </div>
              )}
              {it.kind === 'more' ? (
                <div
                  id={'pal-' + i}
                  role="option"
                  aria-selected={i === sel}
                  className="palette-more"
                  onPointerMove={(e) => {
                    if (e.pointerType === 'touch') return
                    if (i !== sel) {
                      setUserMoved(true)
                      setPickedKey(it.key)
                    }
                  }}
                  onClick={() => it.go()}
                >
                  {it.title}
                </div>
              ) : (
                <div
                  id={'pal-' + i}
                  role="option"
                  aria-selected={i === sel}
                  className={'palette-row' + (it.badge === 'current' && it.group === 'agents' ? ' is-current' : '')}
                  onPointerMove={(e) => {
                    if (e.pointerType === 'touch') return
                    if (i !== sel) {
                      setUserMoved(true)
                      setPickedKey(it.key)
                    }
                  }}
                  onClick={() => it.go()}
                >
                  <span className="palette-ic">{it.icon}</span>
                  <span className="palette-text">
                    <span className="palette-title-line">
                      <span className="palette-title">
                        <Highlight text={it.title} query={search} />
                      </span>
                      {it.badge === 'current' && <span className="palette-badge is-current">{t('palette.current')}</span>}
                      {it.badge === 'open' && <span className="palette-badge is-open">{t('palette.opened')}</span>}
                    </span>
                    {it.sub && (
                      <span className="palette-sub">
                        <Highlight text={it.sub} query={search} />
                      </span>
                    )}
                    {it.branch && (
                      <span className="palette-branch-pill" title={it.branch}>
                        <GitBranch size={11} aria-hidden="true" />
                        <span>
                          <Highlight text={it.branch} query={search} />
                        </span>
                      </span>
                    )}
                  </span>
                  <span className="palette-trail">
                    {it.recent && !hasQuery && <span className="palette-recent-tag">{t('palette.recent')}</span>}
                    {it.statusLabel && (
                      <span
                        className={'palette-status' + (it.statusTone ? ' is-' + it.statusTone : '')}
                        title={it.statusSub ? `${it.statusLabel} · ${it.statusSub}` : undefined}
                      >
                        <span className="palette-sdot" aria-hidden="true" />
                        <span className="palette-status-main">{it.statusLabel}</span>
                        {it.statusSub && <span className="palette-status-sub">· {it.statusSub}</span>}
                      </span>
                    )}
                    {showShortcuts && it.shortcut && <ShortcutCaps shortcut={it.shortcut} />}
                  </span>
                </div>
              )}
            </div>
          )
        })}
      </div>
      {showShortcuts && (
        <div className="palette-foot" aria-hidden="true">
          <span>
            <kbd>↑</kbd> <kbd>↓</kbd> {t('palette.move')}
          </span>
          <span>
            <kbd>↵</kbd> {t('palette.open')}
          </span>
          <span>
            <kbd>Esc</kbd> {t('palette.close')}
          </span>
        </div>
      )}
    </Dialog>
  )
}
