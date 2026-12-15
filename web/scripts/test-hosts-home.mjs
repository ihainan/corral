import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function transpileToDataURL(rel, transforms = []) {
  let src = readSrc(rel)
  for (const [from, to] of transforms) src = src.replace(from, to)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const screenDecorUrl = transpileToDataURL('../src/terminal/screenDecor.ts')
const wrapWidthUrl = transpileToDataURL('../src/terminal/wrapWidth.ts')
const askScreenUrl = transpileToDataURL('../src/terminal/askScreen.ts', [
  ["'./screenDecor'", `'${screenDecorUrl}'`],
  ["'./wrapWidth'", `'${wrapWidthUrl}'`],
])
const menuUrl = transpileToDataURL('../src/terminal/menu.ts', [["'./screenDecor'", `'${screenDecorUrl}'`]])
const tmuxRowUrl = transpileToDataURL('../src/terminal/tmuxRow.ts', [
  ["import type { HerdrAgent, SessionInfo } from '../api'", ''],
  ["import { readAskScreen } from './askScreen'", `import { readAskScreen } from '${askScreenUrl}'`],
  // (Only the module path: the imported names grow, and an exact line silently stopped matching.)
  ["from './menu'", `from '${menuUrl}'`],
])
const hostsLogicUrl = transpileToDataURL('../src/pages/hostsLogic.ts', [
  ["import { usefulSessionTitle } from '../terminal/tmuxRow'", `import { usefulSessionTitle } from '${tmuxRowUrl}'`],
])

const {
  HOSTS_SEARCH_THRESHOLD,
  SWIPE_DIRECTION_RATIO,
  SWIPE_EDGE_GUARD_PX,
  buildCloseSessionConfirmSub,
  buildCloseSessionConfirmTitle,
  buildHostRowMeta,
  buildSessionRowModel,
  filterHostsList,
  filterRunningSessions,
  filterSharedSessions,
  formatHostSubtitle,
  formatNewSessionHostMenuHint,
  newSessionChoiceForHost,
  sessionHasAgents,
  shouldLockHorizontalSwipe,
  shouldShowEmptyRunningSection,
  shouldShowHostsSearch,
  shouldShowHostsSort,
  sortRunningSessions,
} = await import(hostsLogicUrl)

const tr = (key, params = {}) => {
  const map = {
    'hosts.agentsUnknown': '智能体状态暂时取不到',
    'hosts.herdrWaiting': `${params.n} 个智能体在等你`,
    'hosts.herdrWorking': `${params.n} 个智能体在工作`,
    'hosts.herdrDone': `${params.n} 个智能体做完了`,
    'hosts.connecting': '正在连接…',
    'hosts.sessionCountOne': '1 个会话',
    'hosts.sessionCount': `${params.n} 个会话`,
    'hosts.lastConnected': `${params.when}连接过`,
    'hosts.startedAgo': `${params.when}开始`,
    'hosts.closeSessionOf': `结束「${params.name}」？`,
    'term.disconnectNamed': `断开「${params.name}」？`,
  }
  return map[key] ?? key
}

// 1. Search bar visibility threshold (< 6 items hidden unless searching, including shared sessions).
assert.equal(HOSTS_SEARCH_THRESHOLD, 6)
assert.equal(shouldShowHostsSearch(0, 0, ''), false)
assert.equal(shouldShowHostsSearch(1, 0, ''), false)
assert.equal(shouldShowHostsSearch(3, 3, ''), false)
assert.equal(shouldShowHostsSearch(5, 5, '', 5), false)
assert.equal(shouldShowHostsSearch(6, 0, ''), true)
assert.equal(shouldShowHostsSearch(0, 6, ''), true)
assert.equal(shouldShowHostsSearch(0, 0, '', 6), true)
assert.equal(shouldShowHostsSearch(10, 8, ''), true)
assert.equal(shouldShowHostsSearch(1, 0, 'dev'), true)

// 1b. Host sort visibility: desktop/tablet (isPhone=false) always shown when hosts > 0; phone keeps threshold.
assert.equal(shouldShowHostsSort(0, false), false)
assert.equal(shouldShowHostsSort(1, false), true)
assert.equal(shouldShowHostsSort(3, false), true)
assert.equal(shouldShowHostsSort(5, true), false)
assert.equal(shouldShowHostsSort(6, true), true)

// 1c. Horizontal swipe direction tolerance (|dx| > 1.5*|dy|) & left-edge guard (startX >= 20).
assert.equal(SWIPE_EDGE_GUARD_PX, 20)
assert.equal(SWIPE_DIRECTION_RATIO, 1.5)
assert.equal(shouldLockHorizontalSwipe({ dx: -30, dy: 5, startX: 120, wasOpen: false }), true)
assert.equal(shouldLockHorizontalSwipe({ dx: -15, dy: 14, startX: 120, wasOpen: false }), false, 'near-45deg diagonal scroll must not lock swipe')
assert.equal(shouldLockHorizontalSwipe({ dx: -21, dy: 14, startX: 120, wasOpen: false }), false, 'exact 1.5x boundary does not lock')
assert.equal(shouldLockHorizontalSwipe({ dx: -22, dy: 14, startX: 120, wasOpen: false }), true)
assert.equal(shouldLockHorizontalSwipe({ dx: -40, dy: 0, startX: 15, wasOpen: false }), false, 'left edge 20px guard protects iOS back gesture')
assert.equal(shouldLockHorizontalSwipe({ dx: 30, dy: 2, startX: 120, wasOpen: false }), false, 'right swipe on closed row does not lock')
assert.equal(shouldLockHorizontalSwipe({ dx: 30, dy: 2, startX: 120, wasOpen: true }), true, 'right swipe on open row locks to close')

// 2. Running session row model: icon, neutral subtitle (status first + visible distinct title), attention dot, distinguishable menuLabel.
{
  const baseSession = {
    id: 'abcdef123456',
    host_id: 1,
    host_name: '101',
    state: 'running',
    created_at: 1700000000,
    viewers: 1,
    cols: 80,
    rows: 24,
    title: '',
    persistence: 'herdr',
    mux_session: '',
  }

  // Plain / no-agent session -> terminal icon, host · relTime
  const plain = buildSessionRowModel({
    session: baseSession,
    which: 'herdr',
    agents: { waiting: 0, working: 0, done: 0, lost: false },
    stale: false,
    relCreated: '16 分钟前',
    tr,
  })
  assert.equal(plain.iconKind, 'terminal')
  assert.equal(plain.needsAttention, false)
  assert.equal(plain.subtitle, '101 · 16 分钟前')
  assert.equal(plain.menuLabel, '101 · herdr')

  // Working agent without title -> status leads before host · relTime
  const working = buildSessionRowModel({
    session: { ...baseSession, mux_session: 'corral-alice-3' },
    which: 'herdr corral-alice-3',
    agents: { waiting: 0, working: 1, done: 0, lost: false },
    stale: false,
    relCreated: '16 分钟前',
    tr,
  })
  assert.equal(working.iconKind, 'agent')
  assert.equal(working.needsAttention, false)
  assert.equal(working.subtitle, '1 个智能体在工作 · 101 · 16 分钟前')
  assert.equal(working.menuLabel, '101 · herdr corral-alice-3')

  // Waiting agent WITH distinct s.title -> status first, title visibly included right after status!
  const waitingWithTitle = buildSessionRowModel({
    session: { ...baseSession, display_name: 'Acme Services', title: 'fix-auth-flow' },
    which: 'Acme Services',
    agents: { waiting: 1, working: 1, done: 0, lost: false },
    stale: false,
    relCreated: '5 分钟前',
    tr,
  })
  assert.equal(waitingWithTitle.iconKind, 'agent')
  assert.equal(waitingWithTitle.needsAttention, true)
  assert.equal(waitingWithTitle.subtitle, '1 个智能体在等你 · fix-auth-flow · 101 · 5 分钟前')

  // When s.title equals which, do not duplicate it in subtitle.
  const sameTitle = buildSessionRowModel({
    session: { ...baseSession, display_name: 'Acme Services', title: 'Acme Services' },
    which: 'Acme Services',
    agents: { waiting: 0, working: 0, done: 1, lost: false },
    stale: false,
    relCreated: '25 分钟前',
    tr,
  })
  assert.equal(sameTitle.subtitle, '1 个智能体做完了 · 101 · 25 分钟前')

  // Lost or stale WITH distinct title -> unknown status first, title still visible.
  const staleModel = buildSessionRowModel({
    session: { ...baseSession, title: 'release-check' },
    which: 'herdr',
    agents: { waiting: 2, working: 0, done: 0, lost: false },
    stale: true,
    relCreated: '16 分钟前',
    tr,
  })
  assert.equal(staleModel.needsAttention, false)
  assert.equal(staleModel.subtitle, '智能体状态暂时取不到 · release-check · 101 · 16 分钟前')

  // No agent status WITH distinct title -> host · title · relTime
  const plainWithTitle = buildSessionRowModel({
    session: { ...baseSession, persistence: 'none', title: 'cargo build --release' },
    which: '普通终端',
    agents: null,
    stale: false,
    relCreated: '3 小时前',
    tr,
  })
  assert.equal(plainWithTitle.subtitle, '101 · cargo build --release · 3 小时前')

  // Idle agent still present in herdr workspaces -> agent icon
  assert.equal(
    sessionHasAgents(
      { ...baseSession, meta: { t: 'herdr', workspaces: [{ id: 'w1', label: 'main', agents: [{ pane_id: 'p1', status: 'idle' }] }] } },
      { waiting: 0, working: 0, done: 0, lost: false },
    ),
    true,
  )
}

// 3. Host row metadata (session count vs last connected time + attention dot) & subtitle.
{
  const host = {
    id: 1,
    name: '101',
    address: '192.0.2.10',
    port: 22,
    username: 'alice',
    auth: 'key',
    credential_id: 1,
    jump_host_id: null,
    persistence: 'herdr',
    tmux_session: '',
    herdr_session: '',
    created_at: 1,
    updated_at: 1,
    last_connected_at: 100,
    version: 1,
  }
  assert.deepEqual(
    buildHostRowMeta({ host, runningCount: 3, waitingCount: 1, busy: false, relLastConnected: '2 天前', tr }),
    { text: '3 个会话', needsAttention: true, isCount: true },
  )
  assert.deepEqual(
    buildHostRowMeta({ host, runningCount: 1, waitingCount: 0, busy: false, relLastConnected: '2 天前', tr }),
    { text: '1 个会话', needsAttention: false, isCount: true },
  )
  assert.deepEqual(
    buildHostRowMeta({ host, runningCount: 0, waitingCount: 0, busy: false, relLastConnected: '28 天前', tr }),
    { text: '28 天前连接过', needsAttention: false, isCount: false },
  )
  assert.deepEqual(
    buildHostRowMeta({ host, runningCount: 3, waitingCount: 1, busy: true, relLastConnected: '2 天前', tr }),
    { text: '正在连接…', needsAttention: false, isCount: false },
  )

  assert.equal(formatHostSubtitle(host, [host], (n) => `经由 ${n}`), 'alice@192.0.2.10')
  assert.equal(
    formatHostSubtitle({ ...host, port: 2222, jump_host_id: 2 }, [host, { ...host, id: 2, name: 'bastion' }], (n) => `经由 ${n}`),
    'alice@192.0.2.10:2222 · 经由 bastion',
  )

  assert.deepEqual(newSessionChoiceForHost({ ...host, capabilities: { herdr: 'installed', tmux: 'installed' } }), { kind: 'herdr_new' })
  assert.deepEqual(newSessionChoiceForHost({ ...host, persistence: 'tmux', capabilities: { herdr: 'missing', tmux: 'installed' } }), { kind: 'tmux_new' })
  assert.deepEqual(newSessionChoiceForHost({ ...host, persistence: 'none', capabilities: { herdr: 'missing', tmux: 'missing' } }), { kind: 'shell' })
}

// 4. Filtering & ordering for hosts, running sessions, and shared sessions.
{
  const hosts = [
    { id: 1, name: 'zeta', address: '10.0.0.2', username: 'ops', last_connected_at: 300 },
    { id: 2, name: 'alpha', address: '10.0.0.1', username: 'dev', last_connected_at: 100 },
    { id: 3, name: 'beta', address: '10.0.0.3', username: 'ops', last_connected_at: 500 },
  ]
  assert.deepEqual(filterHostsList(hosts, '', 'name').map((h) => h.name), ['alpha', 'beta', 'zeta'])
  assert.deepEqual(filterHostsList(hosts, '', 'recent').map((h) => h.name), ['beta', 'zeta', 'alpha'])
  assert.deepEqual(filterHostsList(hosts, '10.0.0.3', 'name').map((h) => h.name), ['beta'])

  const sessions = [
    { id: 's1', host_name: '101', title: 'build', display_name: 'Acme Services', mux_session: '' },
    { id: 's2', host_name: 'dev-230', title: '', display_name: '', mux_session: 'main' },
  ]
  assert.deepEqual(filterRunningSessions(sessions, (s) => s.display_name || s.mux_session, 'acme').map((s) => s.id), ['s1'])
  assert.deepEqual(filterRunningSessions(sessions, (s) => s.display_name || s.mux_session, '230').map((s) => s.id), ['s2'])

  const shared = [
    { id: 'w1', host_name: 'shared-match', title: 'incident-report', owner_name: 'Alice', created_at: 10 },
    { id: 'w2', host_name: 'prod-db', title: 'migration', owner_name: 'Bob', created_at: 20 },
  ]
  assert.deepEqual(filterSharedSessions(shared, '').map((s) => s.id), ['w1', 'w2'])
  assert.deepEqual(filterSharedSessions(shared, 'shared-match').map((s) => s.id), ['w1'])
  assert.deepEqual(filterSharedSessions(shared, 'bob').map((s) => s.id), ['w2'])
  assert.deepEqual(filterSharedSessions(shared, 'MIGRATION').map((s) => s.id), ['w2'])
  assert.deepEqual(filterSharedSessions(shared, 'no-such-term'), [])
}

// 5. Disconnect / end-session confirmation title shows only session name (no internal id),
//    while host and started time move to the subtitle.
{
  const disconnectTitle = buildCloseSessionConfirmTitle({
    label: 'Acme Services',
    disconnectOnly: true,
    tr,
  })
  assert.equal(disconnectTitle, '断开「Acme Services」？')

  const plainTitle = buildCloseSessionConfirmTitle({
    label: '终端',
    disconnectOnly: false,
    tr,
  })
  assert.equal(plainTitle, '结束「终端」？')

  const sub = buildCloseSessionConfirmSub({
    hostName: '101',
    startedWhen: '16 分钟前',
    tr,
  })
  assert.equal(sub, '101 · 16 分钟前开始')
}

// 6. Hosts.tsx, ui.tsx, CorraldDialogs.tsx & app.css structural and behavioral contracts
//    covering review fixes 1-9 and edge cases A & B.
{
  const hostsSrc = readSrc('../src/pages/Hosts.tsx')
  const uiSrc = readSrc('../src/components/ui.tsx')
  const corraldDlgSrc = readSrc('../src/components/CorraldDialogs.tsx')
  const appCss = readSrc('../src/styles/app.css')
  const i18nSrc = readSrc('../src/i18n.ts')

  // Section rendering & empty state
  assert.match(hostsSrc, /aria-labelledby="hosts-live-title"/)
  assert.match(hostsSrc, /aria-labelledby="hosts-list-title"/)
  assert.match(hostsSrc, /aria-labelledby="hosts-shared-title"/)
  assert.match(hostsSrc, /aria-labelledby="hosts-empty-title"/)
  assert.match(hostsSrc, /className="hosts-group"/)
  assert.match(hostsSrc, /t\('hosts\.empty\.short'\)/)
  assert.match(hostsSrc, /className="btn btn-primary" href="\/hosts\/new"/)

  // Fix 1: Multi-touch/touchcancel aborts drag, clears local offset, and is constrained by single active swipe owner
  assert.match(hostsSrc, /const \[draggingSwipeId, setDraggingSwipeId\] = useState<string \| null>\(null\)/)
  assert.match(hostsSrc, /const abortSwipe = \(closeOpen: boolean\)/)
  assert.match(hostsSrc, /if \(!swipeDragging && \(dragging \|\| dragOffset !== null\)\)/)
  assert.match(hostsSrc, /const isDraggingActive = dragging && swipeDragging && dragOffset !== null/)

  // Fix 2: Always render focusable ⋯ trigger (visually hidden via is-sr-focus until focused on small touch) + Shift+F10/ContextMenu key
  assert.match(hostsSrc, /className=\{'icon-btn hosts-row-more' \+ \(showMoreBtn \? '' : ' is-sr-focus'\)\}/)
  assert.match(hostsSrc, /e\.key === 'ContextMenu' \|\| \(e\.shiftKey && e\.key === 'F10'\)/)
  assert.match(appCss, /\.hosts-row-more\.is-sr-focus:not\(:focus\):not\(:focus-visible\):not\(\[aria-expanded='true'\]\)/)

  // Fix 3: Popover initial focus runs once on mount ([] deps with refs), and Hosts passes stable trigger/onClose callbacks
  const popoverStart = uiSrc.indexOf('function Popover(')
  assert.ok(popoverStart >= 0, 'Popover definition must exist in ui.tsx')
  const popoverSrc = uiSrc.slice(popoverStart, uiSrc.indexOf('// Toasts', popoverStart))
  assert.match(popoverSrc, /const onCloseRef = useRef\(onClose\)/)
  assert.match(popoverSrc, /const triggerRef = useRef\(trigger\)/)
  assert.match(popoverSrc, /ref\.current\?\.querySelector<HTMLElement>\(PICKABLE\)\?\.focus\(\)[\s\S]*\}, \[\]\)/)
  assert.match(hostsSrc, /trigger=\{getTrigger\}/)
  assert.match(hostsSrc, /onClose=\{closeMenu\}/)

  // Fix 4: Confirm / Dialog / Alert / DeleteHostAlert support returnFocus so cancel/confirm restores focus cleanly
  assert.match(uiSrc, /returnFocus\?: \(\) => HTMLElement \| null/)
  assert.match(corraldDlgSrc, /returnFocus\?: \(\) => HTMLElement \| null/)
  assert.match(hostsSrc, /returnFocus=\{resolveReturnFocus\(returnFocus\)\}/)
  assert.match(hostsSrc, /onSelect: \(\) => onClose\(model\.confirmLabel, getTrigger\)/)

  // Fix 5: Shared sessions filtered by query, included in search threshold & noSearchMatch
  assert.match(hostsSrc, /shouldShowHostsSearch\(hosts\?\.length \?\? 0, running\.length, q, shared\.length\)/)
  assert.match(hostsSrc, /const shownShared = filterSharedSessions\(shared, q\)/)
  assert.match(hostsSrc, /shownRunning\.length === 0 && shownShared\.length === 0 && shownHosts\.length === 0/)

  // Fix 7: Distinguishable accessible names (host in session menu/button, owner + aria-describedby on shared link)
  assert.match(hostsSrc, /aria-label=\{joinLabel\(t\('common\.more'\), model\.menuLabel\)\}/)
  assert.match(hostsSrc, /label=\{model\.menuLabel\}\s+heading=\{model\.menuLabel\}/)
  assert.match(hostsSrc, /aria-label=\{joinClause\(`\$\{s\.host_name\}\$\{s\.title \? ' · ' \+ s\.title : ''\}`, t\('watch\.sharedBy', \{ owner: s\.owner_name \}\)\)\}/)
  assert.match(hostsSrc, /aria-describedby=\{'sh-' \+ s\.id\}/)

  // Fix 8: Desktop/tablet sort always available when hosts > 0
  assert.match(hostsSrc, /const showSort = shouldShowHostsSort\(hosts\?\.length \?\? 0, !showMoreBtn\)/)

  // Fix 9: Clicking an already-open ⋯ button toggles the menu closed (HostRow opens bottom sheet on coarse touch)
  assert.equal(
    (hostsSrc.match(/setMenuState\(\(cur\) => \(cur \? null : \{ anchor: rect, at: 'below', sheet: (?:false|coarse) \}\)\)/g) || []).length,
    2,
    'both SessionRow and HostRow ⋯ buttons must toggle menuState',
  )

  // Edge case A: Long-press click suppression starts timer on touchend (Infinity while held, Date.now()+500 on release)
  assert.match(hostsSrc, /suppressClickUntil\.current = Infinity/)
  assert.match(hostsSrc, /suppressClickUntil\.current = Date\.now\(\) \+ LONG_PRESS_CLICK_SUPPRESS_MS/)

  // Edge case B: Horizontal swipe uses shouldLockHorizontalSwipe
  assert.match(hostsSrc, /shouldLockHorizontalSwipe\(\{ dx, dy, startX: x0, wasOpen \}\)/)

  // Disconnect / end session confirmation dialog & preserved features
  assert.match(hostsSrc, /<Confirm[\s\S]*sub=\{buildCloseSessionConfirmSub\([\s\S]*body=\{t\(pol\.bodyKey\)\}[\s\S]*confirm=\{t\(pol\.actionKey\)\}[\s\S]*danger=\{pol\.danger\}/)
  assert.match(hostsSrc, /await api\('DELETE', '\/api\/sessions\/' \+ s\.id\)/)
  assert.ok(!hostsSrc.includes('live-close'), 'session rows must not render a permanent × close button')
  assert.match(hostsSrc, /hosts-swipe-end hosts-swipe-disconnect/)
  assert.match(hostsSrc, /t\(newSessionLabelKey\(newChoice\)\)/)
  assert.match(hostsSrc, /<DeleteHostAlert/)
  assert.match(hostsSrc, /<AccessTierBadge/)
  assert.match(hostsSrc, /h\.credential_unreadable/)
  assert.match(hostsSrc, /syncHostInstallHintMuted\(item\.id, !!item\.install_hints_muted, hintSeq\)/)

  // CSS contracts
  assert.match(appCss, /\.hosts-item \+ \.hosts-item::before\s*\{[^}]*left:\s*48px;/)
  assert.match(appCss, /\.hosts-add-btn\s*\{[^}]*width:\s*44px;[^}]*height:\s*44px;/)
  assert.match(appCss, /\.hosts-wrap\s*\{[^}]*max-width:\s*calc\(720px \+ 32px\);/)
  const subBlock = /\.hosts-row-sub\s*\{([^}]*)\}/.exec(appCss)?.[1] ?? ''
  assert.ok(subBlock && !subBlock.includes('font-mono'), '.hosts-row-sub must use regular UI font, not monospace')

  // All new i18n keys present in both zh and en
  for (const key of [
    'hosts.empty.short',
    'hosts.newSession',
    'hosts.sessionCount',
    'hosts.sessionCountOne',
    'hosts.searchAll',
    'hosts.noMatchAll',
    'hosts.needsAttention',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replaceAll('.', '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `expected both zh and en entries for ${key}`)
  }

  // Running sessions with identical created_at sort deterministically regardless of input order.
  const mkSess = (id, created_at) => ({
    id,
    host_id: 1,
    host_name: 'dev-box',
    state: 'running',
    created_at,
    viewers: 1,
    cols: 80,
    rows: 24,
    title: '',
    persistence: 'herdr',
    mux_session: '',
  })
  const waitingMap = new Map([
    ['s-w2', 1],
    ['s-w1', 2],
  ])
  const waitingIn = (s) => waitingMap.get(s.id) ?? 0
  const sameTs = 1700000000
  const permA = [mkSess('s-d', sameTs), mkSess('s-w2', sameTs), mkSess('s-b', sameTs), mkSess('s-w1', sameTs), mkSess('s-a', sameTs), mkSess('s-c', sameTs)]
  const permB = [mkSess('s-c', sameTs), mkSess('s-a', sameTs), mkSess('s-w1', sameTs), mkSess('s-d', sameTs), mkSess('s-b', sameTs), mkSess('s-w2', sameTs)]
  const wantOrder = ['s-w1', 's-w2', 's-a', 's-b', 's-c', 's-d']
  assert.deepEqual(sortRunningSessions(permA, waitingIn).map((s) => s.id), wantOrder)
  assert.deepEqual(sortRunningSessions(permB, waitingIn).map((s) => s.id), wantOrder)
  assert.match(hostsSrc, /sortRunningSessions\(/)

  // Empty running section visibility rules
  assert.equal(
    shouldShowEmptyRunningSection({
      runningCount: 0,
      hostCount: 2,
      sessionsLoaded: true,
      sessionsFailed: false,
      hasSearch: false,
      onboardingVisible: false,
    }),
    true,
  )
  assert.equal(
    shouldShowEmptyRunningSection({
      runningCount: 1,
      hostCount: 2,
      sessionsLoaded: true,
      sessionsFailed: false,
      hasSearch: false,
      onboardingVisible: false,
    }),
    false,
  )
  assert.equal(
    shouldShowEmptyRunningSection({
      runningCount: 0,
      hostCount: 0,
      sessionsLoaded: true,
      sessionsFailed: false,
      hasSearch: false,
      onboardingVisible: false,
    }),
    false,
  )
  assert.equal(
    shouldShowEmptyRunningSection({
      runningCount: 0,
      hostCount: null,
      sessionsLoaded: true,
      sessionsFailed: false,
      hasSearch: false,
      onboardingVisible: false,
    }),
    false,
  )
  assert.equal(
    shouldShowEmptyRunningSection({
      runningCount: 0,
      hostCount: 2,
      sessionsLoaded: false,
      sessionsFailed: false,
      hasSearch: false,
      onboardingVisible: false,
    }),
    false,
  )
  assert.equal(
    shouldShowEmptyRunningSection({
      runningCount: 0,
      hostCount: 2,
      sessionsLoaded: true,
      sessionsFailed: true,
      hasSearch: false,
      onboardingVisible: false,
    }),
    false,
  )
  assert.equal(
    shouldShowEmptyRunningSection({
      runningCount: 0,
      hostCount: 2,
      sessionsLoaded: true,
      sessionsFailed: false,
      hasSearch: true,
      onboardingVisible: false,
    }),
    false,
  )
  assert.equal(
    shouldShowEmptyRunningSection({
      runningCount: 0,
      hostCount: 2,
      sessionsLoaded: true,
      sessionsFailed: false,
      hasSearch: false,
      onboardingVisible: true,
    }),
    false,
  )

  // Duplicate host disambiguation in the new-session host menu
  const dupHosts = [
    { id: 1, name: 'unique', username: 'u', address: '10.0.0.1', port: 22, last_connected_at: 0 },
    { id: 2, name: 'prod', username: 'root', address: '10.0.0.2', port: 22, last_connected_at: 100 },
    { id: 3, name: 'prod', username: 'root', address: '10.0.0.3', port: 2222, last_connected_at: 0 },
    { id: 4, name: 'dup', username: 'ops', address: '10.0.0.4', port: 22, last_connected_at: 100 },
    { id: 5, name: 'dup', username: 'ops', address: '10.0.0.4', port: 22, last_connected_at: 0 },
  ]
  const hintOpts = {
    viaLabel: (n) => `via ${n}`,
    relTime: () => '1m ago',
    lastConnectedLabel: (w) => `last ${w}`,
    neverConnectedLabel: 'never',
  }
  assert.equal(formatNewSessionHostMenuHint(dupHosts[0], dupHosts, hintOpts), undefined)
  assert.equal(formatNewSessionHostMenuHint(dupHosts[1], dupHosts, hintOpts), 'root@10.0.0.2')
  assert.equal(formatNewSessionHostMenuHint(dupHosts[2], dupHosts, hintOpts), 'root@10.0.0.3:2222')
  assert.equal(formatNewSessionHostMenuHint(dupHosts[3], dupHosts, hintOpts), 'ops@10.0.0.4 · last 1m ago')
  assert.equal(formatNewSessionHostMenuHint(dupHosts[4], dupHosts, hintOpts), 'ops@10.0.0.4 · never')
}

console.log('hosts-home: all tests passed')
