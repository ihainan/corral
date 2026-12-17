import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import {
  Bot,
  FileDiff,
  Film,
  FolderOpen,
  Gauge,
  KeyRound,
  Languages,
  Link2,
  Monitor,
  Moon,
  PanelLeft,
  Pin,
  PinOff,
  Plus,
  ScrollText,
  Search,
  Server,
  ServerCog,
  Settings,
  SquareTerminal,
  Sun,
  Users,
  X,
} from 'lucide-react'
import { api, type Host } from './api'
import { useSession } from './app'
import { getLang, setLang, t, type I18nKey } from './i18n'
import { match, navigate, usePath } from './router'
import { copyText, Dialog, keysInUse, useMedia, useToast } from './components/ui'
import { useConnect } from './connect'
import { knownSession, listAgents, matchQuery, rowTitle, useRunningSessions, type AgentRow } from './terminal/agents'
import { buildAgentAddress, sessionMuxKind } from './terminal/sessionName'
import { rowFailedOf } from './terminal/agentOrder'
import { countBgWork, formatBgRunningNote } from './terminal/sideState'
import { dedupeRowSubtitle, tmuxSingleSubtitle } from './terminal/tmuxRow'
import { useKeptConvoVersion } from './terminal/conversation'
import { AgentIcon } from './terminal/agentIcons'
import { askNewAgent } from './terminal/newAgent'
import { buildTerminalNewAgentAsk, NEW_AGENT_KEY } from './terminal/newAgentPolicy'
import { openSettingsModal } from './pages/Settings'
import { readFront, readTabs } from './pages/agentTabs'
import { toggleConvoSidebar } from './terminal/Conversation'
import { setPrefs, usePrefs } from './prefs'
import { useWorkbench } from './workbench'
import { composing, railKeyName } from './terminal/pageKeys'
import {
  agentPaletteStatus,
  applyPalettePrefix,
  capGroupItems,
  dispatchPaletteAction,
  highlightMatches,
  initialPaletteSelection,
  isPaletteShortcut,
  moreItemKey,
  noteRecentAgent,
  PALETTE_CAPS,
  paletteAriaKeyshortcuts,
  paletteShortcutLabel,
  parsePaletteQuery,
  readRecentAgents,
  resolveActiveAgentTab,
  resolveFocusedAgentKey,
  sortPaletteAgents,
  stepPaletteSelection,
  type PaletteGroup,
  type PalettePrefix,
  type PaletteStatusTone,
} from './paletteLogic'

// The command palette (workbench 11-23): one box to go anywhere — an agent
// by what it is doing, a host to connect to, a page, a command, a new agent.
// ⌘K on Mac, Ctrl+Shift+K on Windows/Linux (avoids browser/terminal Ctrl+K).
export const OPEN_PALETTE = 'corral:open-palette'
export const openPalette = () => window.dispatchEvent(new Event(OPEN_PALETTE))
export const PALETTE_IS_MAC = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)
const mac = PALETTE_IS_MAC
export const PALETTE_KEY = paletteShortcutLabel(PALETTE_IS_MAC)
export const PALETTE_ARIA_KEY = paletteAriaKeyshortcuts(PALETTE_IS_MAC)

type Group = PaletteGroup

type Item = {
  key: string
  group: Group
  kind?: 'more'
  icon: ReactNode
  title: string
  sub?: string
  badge?: 'current' | 'open'
  statusLabel?: string
  statusSub?: string
  statusTone?: PaletteStatusTone
  shortcut?: string
  keywords?: string
  go: () => void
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

export function PaletteHost() {
  const [open, setOpen] = useState(false)
  const wb = useWorkbench()
  const wbRef = useRef(wb)
  wbRef.current = wb
  const openRef = useRef(open)
  openRef.current = open
  // (Kept while closed: a host's connection asks its questions after the palette has gone.)
  const fresh = useConnect((s) => navigate('/t/' + s.id))
  useEffect(() => {
    const onOpen = () => setOpen(true)
    const onKey = (e: KeyboardEvent) => {
      if (!wbRef.current || !isPaletteShortcut(e, PALETTE_IS_MAC) || composing(e)) return
      // (Not over another dialog — settings, a form half filled: going somewhere from
      // here would leave it over the page, or drop what was typed. Itself open: closed.)
      if (!openRef.current && document.documentElement.classList.contains('modal-open')) return
      e.preventDefault()
      setOpen((v) => !v)
    }
    window.addEventListener(OPEN_PALETTE, onOpen)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener(OPEN_PALETTE, onOpen)
      window.removeEventListener('keydown', onKey)
    }
  }, [])
  return (
    <>
      {open && <Palette onClose={() => setOpen(false)} onHost={(h) => fresh.connect(h)} />}
      {fresh.dialogs}
    </>
  )
}

function Palette({ onClose, onHost }: { onClose: () => void; onHost: (h: Host) => void }) {
  const [q, setQ] = useState('')
  const [expanded, setExpanded] = useState<Partial<Record<Group, boolean>>>({})
  const [pickedKey, setPickedKey] = useState<string | null>(null)
  const [userMoved, setUserMoved] = useState(false)
  const path = usePath()
  const { me, boot } = useSession()
  const prefs = usePrefs()
  const toast = useToast()
  const wb = useWorkbench()
  const wide700 = useMedia('(min-width: 700px)')
  const wide900 = useMedia('(min-width: 900px)')
  const phoneSheet = useMedia('(max-width: 599.98px)')
  const coarse = useMedia('(pointer: coarse)')
  const showShortcuts = !coarse || keysInUse()
  const inputRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLDivElement>(null)

  // (The agents as the list has them: read now, as the list reads them, while open.)
  const { sessions } = useRunningSessions(true, 5000)
  const keptConvoVer = useKeptConvoVersion()
  const [hosts, setHosts] = useState<Host[] | null>(null)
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
  const tabs = useMemo(() => readTabs(userId) ?? [], [userId])
  const frontTabId = useMemo(() => readFront(), [])
  const frontTab = useMemo(() => tabs.find((x) => x.id === frontTabId) ?? null, [tabs, frontTabId])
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

  const rows: AgentRow[] = useMemo(() => (sessions ? listAgents(sessions).rows : []), [sessions])

  const currentAgentKey = useMemo(
    () =>
      resolveFocusedAgentKey({
        path,
        search: location.search,
        wide700,
        frontTab,
        rows,
      }),
    [path, rows, frontTab, wide700],
  )

  const activeTab = useMemo(
    () => resolveActiveAgentTab(tabs, frontTab, currentAgentKey),
    [tabs, frontTab, currentAgentKey],
  )

  const currentItemKey = currentAgentKey ? 'a ' + currentAgentKey : null
  const currentRow = useMemo(() => (currentAgentKey ? rows.find((r) => r.key === currentAgentKey) ?? null : null), [rows, currentAgentKey])
  const inAgentConvo = path === '/agents' && (!!currentAgentKey || (wide700 && !!activeTab))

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
    const showAgents = parsed.mode === 'all' || parsed.mode === 'agents'
    const showHosts = parsed.mode === 'all' || parsed.mode === 'hosts'
    const showCommands = parsed.mode === 'all' || parsed.mode === 'commands'
    const caps = parsed.mode === 'all' ? PALETTE_CAPS.all : PALETTE_CAPS.single

    const allAgents: Item[] = showAgents
      ? sortPaletteAgents(
          rows.map((r) => ({
            row: r,
            key: r.key,
            status: r.status,
            lost: r.lost,
            since: r.a.since,
            recentAt: recentMap[r.key],
            hostName: r.s.host_name,
            ws: r.ws,
          })),
        )
          .filter(({ row: r }) => matchQuery(search, rowTitle(r), r.s.host_name, r.ws, r.a.cwd, r.a.agent, sessionMuxKind(r.s)))
          .map(({ row: r }): Item => {
            const bgTasks = r.a.bg_agent_list?.map((x) => ({ kind: 'agent', id: x.id, agent: x.agent, task: x.task, live: true }))
            const bgCmds = r.a.bg_cmds ? { n: r.a.bg_cmds, list: r.a.bg_cmd_list, tasks: r.a.bg_cmd_tasks } : undefined
            const st = agentPaletteStatus({
              status: r.status,
              lost: r.lost,
              reconnecting: r.reconnecting,
              bg: r.bg,
              cmds: bgCmds,
              tasks: bgTasks,
              failed: rowFailedOf(r, r.status),
            })
            const statusSub = st.hasBg
              ? formatBgRunningNote(countBgWork({ bgN: r.a.bg_n, cmds: bgCmds, tasks: bgTasks }), t, 'convo.status.bg')
              : undefined
            const isCur = r.key === currentAgentKey
            const isOpen = !isCur && openTabKeys.has(r.key)
            const title = rowTitle(r)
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
              icon: <AgentIcon program={r.a.agent} size={16} bare />,
              title,
              sub,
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
            icon: <Server size={16} strokeWidth={1.75} aria-hidden="true" />,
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
        const termMatch = !host ? match('/t/:id', path) : null
        const termSess = termMatch ? (sessions?.find((x) => x.id === termMatch.id) ?? knownSession(termMatch.id)) : null
        const ask = host ? { hostId: host.id, hostName: host.name } : termMatch ? buildTerminalNewAgentAsk(termSess, termMatch.id) : undefined
        if (path === '/agents') {
          askNewAgent(ask)
        } else {
          navigate('/agents', false, null, false, () => askNewAgent(ask))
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
        if (activeTab && path === '/agents' && (!currentAgentKey || activeTab.key === currentAgentKey)) {
          const tabSess = (sessions ?? []).find((x) => x.id === activeTab.s)
          return location.origin + buildAgentAddress({ s: activeTab.s, pane: activeTab.pane, session: tabSess })
        }
        if (path.startsWith('/t/')) return location.origin + location.pathname + location.search
        return ''
      })()

      const coreCommands: Item[] = [
        {
          key: 'c new',
          group: 'commands',
          icon: <Plus size={16} aria-hidden="true" />,
          title: t('palette.newAgent'),
          shortcut: NEW_AGENT_KEY,
          keywords: 'new agent create 新建 智能体',
          go: go(() => openNewAgent()),
        },
        ...(inAgentConvo
          ? ([
              {
                key: 'c files',
                group: 'commands',
                icon: <FolderOpen size={16} strokeWidth={1.75} aria-hidden="true" />,
                title: t('palette.openFiles'),
                keywords: 'files folder explorer dock 文件 面板',
                go: go(() => dispatchPaletteAction({ type: 'open-dock', tab: 'files', targetKey: currentAgentKey ?? undefined })),
              },
              {
                key: 'c changes',
                group: 'commands',
                icon: <FileDiff size={16} strokeWidth={1.75} aria-hidden="true" />,
                title: t('palette.openChanges'),
                keywords: 'changes diff git dock 改动 变更 面板',
                go: go(() => dispatchPaletteAction({ type: 'open-dock', tab: 'changes', targetKey: currentAgentKey ?? undefined })),
              },
              ...(curLink
                ? [
                    {
                      key: 'c copylink',
                      group: 'commands' as const,
                      icon: <Link2 size={16} strokeWidth={1.75} aria-hidden="true" />,
                      title: t('palette.copyLink'),
                      keywords: 'copy link url share 复制 链接 会话',
                      go: go(() => void copyText(curLink).then((ok) => toast(ok ? t('tabs.menu.copied') : curLink))),
                    },
                  ]
                : []),
              ...(wide700 && activeTab
                ? [
                    {
                      key: 'c pintab',
                      group: 'commands' as const,
                      icon: activeTab.preview ? <Pin size={16} strokeWidth={1.75} aria-hidden="true" /> : <PinOff size={16} strokeWidth={1.75} aria-hidden="true" />,
                      title: t(activeTab.preview ? 'palette.pinTab' : 'palette.unpinTab'),
                      keywords: 'pin unpin tab preview 固定 取消固定 标签',
                      go: go(() =>
                        dispatchPaletteAction({
                          type: activeTab.preview ? 'pin-tab' : 'unpin-tab',
                          tabId: activeTab.id,
                          targetKey: currentAgentKey ?? undefined,
                        }),
                      ),
                    },
                    {
                      key: 'c closetab',
                      group: 'commands' as const,
                      icon: <X size={16} strokeWidth={1.75} aria-hidden="true" />,
                      title: t('palette.closeTab'),
                      keywords: 'close tab 关闭 当前 标签',
                      go: go(() =>
                        dispatchPaletteAction({
                          type: 'close-tab',
                          tabId: activeTab.id,
                          targetKey: currentAgentKey ?? undefined,
                        }),
                      ),
                    },
                  ]
                : []),
            ] as Item[])
          : curLink
            ? [
                {
                  key: 'c copylink',
                  group: 'commands' as const,
                  icon: <Link2 size={16} strokeWidth={1.75} aria-hidden="true" />,
                  title: t('palette.copyLink'),
                  keywords: 'copy link url share 复制 链接 会话',
                  go: go(() => void copyText(curLink).then((ok) => toast(ok ? t('tabs.menu.copied') : curLink))),
                },
              ]
            : []),
        ...(path === '/agents' && wide900
          ? [
              {
                key: 'c sidebar',
                group: 'commands' as const,
                icon: <PanelLeft size={16} strokeWidth={1.75} aria-hidden="true" />,
                title: t('palette.toggleSidebar'),
                shortcut: mac ? '⌘B' : 'Ctrl+B',
                keywords: 'sidebar fold toggle list 侧栏 侧边栏 列表',
                go: go(() => toggleConvoSidebar()),
              },
            ]
          : []),
        {
          key: 'c theme-light',
          group: 'commands',
          icon: <Sun size={16} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.themeLight'),
          badge: prefs.theme === 'light' ? 'current' : undefined,
          keywords: 'theme light appearance 主题 浅色 外观',
          go: go(() => setPrefs({ theme: 'light' })),
        },
        {
          key: 'c theme-dark',
          group: 'commands',
          icon: <Moon size={16} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.themeDark'),
          badge: prefs.theme === 'dark' ? 'current' : undefined,
          keywords: 'theme dark appearance 主题 深色 暗色 外观',
          go: go(() => setPrefs({ theme: 'dark' })),
        },
        {
          key: 'c theme-system',
          group: 'commands',
          icon: <Monitor size={16} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.themeSystem'),
          badge: prefs.theme === 'system' ? 'current' : undefined,
          keywords: 'theme system auto appearance 主题 跟随系统 自动 外观',
          go: go(() => setPrefs({ theme: 'system' })),
        },
        {
          key: 'c lang',
          group: 'commands',
          icon: <Languages size={16} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.switchLang', { lang: nextLangLabel }),
          keywords: 'language lang locale chinese english 切换 语言 中文 英文',
          go: go(() => setLang(nextLang)),
        },
        {
          key: 'c agents',
          group: 'commands',
          icon: <Bot size={16} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.toAgents'),
          shortcut: railShortcut.agents,
          keywords: 'agents conversations 智能体 对话',
          go: go(() => navigate('/agents')),
        },
        ...(wide700
          ? [
              {
                key: 'c terms',
                group: 'commands' as const,
                icon: <SquareTerminal size={16} strokeWidth={1.75} aria-hidden="true" />,
                title: t('palette.toTerminals'),
                shortcut: railShortcut.terminals,
                keywords: 'terminals ssh shell 终端',
                go: go(() => navigate('/t')),
              },
            ]
          : []),
        {
          key: 'c hosts',
          group: 'commands',
          icon: <Server size={16} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.toHosts'),
          shortcut: railShortcut.hosts,
          keywords: 'hosts servers 主机',
          go: go(() => navigate('/')),
        },
        {
          key: 'c keys',
          group: 'commands',
          icon: <KeyRound size={16} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.toKeys'),
          shortcut: railShortcut.keys,
          keywords: 'keys ssh 密钥',
          go: go(() => navigate('/keys')),
        },
        ...(boot.recordings
          ? [
              {
                key: 'c recordings',
                group: 'commands' as const,
                icon: <Film size={16} strokeWidth={1.75} aria-hidden="true" />,
                title: t('palette.toRecordings'),
                shortcut: railShortcut.recordings,
                keywords: 'recordings replay 录像 回放',
                go: go(() => navigate('/recordings')),
              },
            ]
          : []),
        {
          key: 'c subscriptions',
          group: 'commands',
          icon: <Gauge size={16} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.subscriptions'),
          keywords: 'subscriptions quota usage 订阅 额度 用量',
          go: go(() => openSettingsModal('subscriptions')),
        },
        {
          key: 'c settings',
          group: 'commands',
          icon: <Settings size={16} strokeWidth={1.75} aria-hidden="true" />,
          title: t('palette.settings'),
          shortcut: mac ? '⌘,' : 'Ctrl+,',
          keywords: 'settings preferences 设置 偏好',
          go: go(() => openSettingsModal()),
        },
        ...(me?.role === 'admin'
          ? ([
              {
                key: 'c admin-users',
                group: 'commands',
                icon: <Users size={16} strokeWidth={1.75} aria-hidden="true" />,
                title: t('palette.adminUsers'),
                keywords: 'admin users accounts 管理 用户 用户管理 账号',
                go: go(() => navigate('/admin/users')),
              },
              {
                key: 'c admin-audit',
                group: 'commands',
                icon: <ScrollText size={16} strokeWidth={1.75} aria-hidden="true" />,
                title: t('palette.adminAudit'),
                keywords: 'admin audit logs 管理 审计 日志',
                go: go(() => navigate('/admin/audit')),
              },
              {
                key: 'c admin-settings',
                group: 'commands',
                icon: <ServerCog size={16} strokeWidth={1.75} aria-hidden="true" />,
                title: t('palette.adminSettings'),
                keywords: 'admin system settings config 管理 系统设置',
                go: go(() => openSettingsModal('sysconf')),
              },
            ] as Item[])
          : []),
      ]

      const hostCommands: Item[] = [
        ...muxHosts.map(
          (h): Item => ({
            key: 'c new-host-' + h.id,
            group: 'commands',
            icon: <Plus size={16} aria-hidden="true" />,
            title: t('palette.newAgentOn', { name: h.name }),
            keywords: `new agent host ${h.name} 新建 智能体 主机`,
            go: go(() => openNewAgent(h)),
          }),
        ),
        ...(hosts ?? []).map(
          (h): Item => ({
            key: 'c term-host-' + h.id,
            group: 'commands',
            icon: <SquareTerminal size={16} strokeWidth={1.75} aria-hidden="true" />,
            title: t('palette.openTerminalOn', { name: h.name }),
            sub: `${h.username}@${h.address}${h.port === 22 ? '' : ':' + h.port}`,
            keywords: `terminal ssh connect host ${h.name} ${h.address} 终端 打开 主机`,
            go: go(() => onHost(h)),
          }),
        ),
      ]

      allCommands = [...coreCommands, ...hostCommands].filter((c) => matchQuery(search, c.title, c.sub, c.keywords))
    }

    const cappedAgents = capGroupItems(allAgents, caps.agents, !!expanded.agents)
    const cappedHosts = capGroupItems(allHosts, caps.hosts, !!expanded.hosts)
    const cappedCommands = capGroupItems(allCommands, caps.commands, !!expanded.commands)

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

    return {
      items: [
        ...withMore('agents', cappedAgents),
        ...withMore('hosts', cappedHosts),
        ...withMore('commands', cappedCommands),
      ],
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
    path,
    onClose,
    onHost,
    recentMap,
    currentAgentKey,
    currentRow,
    openTabKeys,
    inAgentConvo,
    wide700,
    wide900,
    activeTab,
    prefs.theme,
    railShortcut,
    boot.recordings,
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
      hasQuery: !!search.trim(),
      mode: parsed.mode,
    })
  }, [items.length, userMoved, pickedKey, itemKeys, currentItemKey, search, parsed.mode])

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
        <Search size={16} className="palette-search-ic" aria-hidden="true" />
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
            <X size={14} aria-hidden="true" />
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
                  </span>
                  <span className="palette-trail">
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
                    {showShortcuts && it.shortcut && <kbd className="palette-kbd">{it.shortcut}</kbd>}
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
