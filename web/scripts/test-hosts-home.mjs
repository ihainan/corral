import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function loadTs(rel) {
  const { outputText } = ts.transpileModule(readSrc(rel), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const {
  HOSTS_SEARCH_THRESHOLD,
  buildCloseSessionConfirmTitle,
  buildHostRowMeta,
  buildSessionRowModel,
  filterHostsList,
  filterRunningSessions,
  formatHostSubtitle,
  newSessionChoiceForHost,
  sessionHasAgents,
  shouldShowHostsSearch,
} = await loadTs('../src/pages/hostsLogic.ts')

const tr = (key, params = {}) => {
  const map = {
    'hosts.agentsUnknown': '智能体状态暂时取不到',
    'hosts.herdrWaiting': `${params.n} 个智能体在等你`,
    'hosts.herdrWorking': `${params.n} 个智能体在工作`,
    'hosts.herdrDone': `${params.n} 个智能体做完了`,
    'hosts.connecting': '正在连接…',
    'hosts.sessionCountOne': '1 个会话',
    'hosts.sessionCount': `${params.n} 个会话`,
    'hosts.startedAgo': `${params.when}开始`,
    'hosts.closeSessionOf': `结束「${params.name}」？`,
  }
  return map[key] ?? key
}

// 1. Search bar visibility threshold (< 6 items hidden unless searching).
assert.equal(HOSTS_SEARCH_THRESHOLD, 6)
assert.equal(shouldShowHostsSearch(0, 0, ''), false)
assert.equal(shouldShowHostsSearch(1, 0, ''), false)
assert.equal(shouldShowHostsSearch(3, 3, ''), false)
assert.equal(shouldShowHostsSearch(5, 5, ''), false)
assert.equal(shouldShowHostsSearch(6, 0, ''), true)
assert.equal(shouldShowHostsSearch(0, 6, ''), true)
assert.equal(shouldShowHostsSearch(10, 8, ''), true)
assert.equal(shouldShowHostsSearch(1, 0, 'dev'), true)

// 2. Running session row model: icon, neutral subtitle, attention dot.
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

  // Working agent -> agent icon, host · working · relTime, no attention dot
  const working = buildSessionRowModel({
    session: { ...baseSession, mux_session: 'corral-ihainan-3' },
    which: 'herdr corral-ihainan-3',
    agents: { waiting: 0, working: 1, done: 0, lost: false },
    stale: false,
    relCreated: '16 分钟前',
    tr,
  })
  assert.equal(working.iconKind, 'agent')
  assert.equal(working.needsAttention, false)
  assert.equal(working.subtitle, '101 · 1 个智能体在工作 · 16 分钟前')

  // Waiting agent -> agent icon, attention dot = true
  const waiting = buildSessionRowModel({
    session: { ...baseSession, display_name: 'ZGCAI Services' },
    which: 'ZGCAI Services',
    agents: { waiting: 1, working: 1, done: 0, lost: false },
    stale: false,
    relCreated: '5 分钟前',
    tr,
  })
  assert.equal(waiting.iconKind, 'agent')
  assert.equal(waiting.needsAttention, true)
  assert.equal(waiting.subtitle, '101 · 1 个智能体在等你 · 5 分钟前')

  // Done agent -> agent icon, no attention dot
  const done = buildSessionRowModel({
    session: { ...baseSession, display_name: 'ZGCAI Services' },
    which: 'ZGCAI Services',
    agents: { waiting: 0, working: 0, done: 1, lost: false },
    stale: false,
    relCreated: '25 分钟前',
    tr,
  })
  assert.equal(done.iconKind, 'agent')
  assert.equal(done.needsAttention, false)
  assert.equal(done.subtitle, '101 · 1 个智能体做完了 · 25 分钟前')

  // Lost or stale -> unknown state, no attention dot
  const staleModel = buildSessionRowModel({
    session: baseSession,
    which: 'herdr',
    agents: { waiting: 2, working: 0, done: 0, lost: false },
    stale: true,
    relCreated: '16 分钟前',
    tr,
  })
  assert.equal(staleModel.needsAttention, false)
  assert.equal(staleModel.subtitle, '101 · 智能体状态暂时取不到 · 16 分钟前')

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
    address: '192.168.100.101',
    port: 22,
    username: 'ihainan',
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
    { text: '28 天前', needsAttention: false, isCount: false },
  )
  assert.deepEqual(
    buildHostRowMeta({ host, runningCount: 3, waitingCount: 1, busy: true, relLastConnected: '2 天前', tr }),
    { text: '正在连接…', needsAttention: false, isCount: false },
  )

  assert.equal(formatHostSubtitle(host, [host], (n) => `经由 ${n}`), 'ihainan@192.168.100.101')
  assert.equal(
    formatHostSubtitle({ ...host, port: 2222, jump_host_id: 2 }, [host, { ...host, id: 2, name: 'bastion' }], (n) => `经由 ${n}`),
    'ihainan@192.168.100.101:2222 · 经由 bastion',
  )

  assert.deepEqual(newSessionChoiceForHost({ ...host, capabilities: { herdr: 'installed', tmux: 'installed' } }), { kind: 'herdr_new' })
  assert.deepEqual(newSessionChoiceForHost({ ...host, persistence: 'tmux', capabilities: { herdr: 'missing', tmux: 'installed' } }), { kind: 'tmux_new' })
  assert.deepEqual(newSessionChoiceForHost({ ...host, persistence: 'none', capabilities: { herdr: 'missing', tmux: 'missing' } }), { kind: 'shell' })
}

// 4. Filtering & ordering for hosts and running sessions.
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
    { id: 's1', host_name: '101', title: 'build', display_name: 'ZGCAI Services', mux_session: '' },
    { id: 's2', host_name: 'dev-230', title: '', display_name: '', mux_session: 'main' },
  ]
  assert.deepEqual(filterRunningSessions(sessions, (s) => s.display_name || s.mux_session, 'zgcai').map((s) => s.id), ['s1'])
  assert.deepEqual(filterRunningSessions(sessions, (s) => s.display_name || s.mux_session, '230').map((s) => s.id), ['s2'])
}

// 5. End-session confirmation title includes host, label, started time, and short session id.
{
  const title = buildCloseSessionConfirmTitle({
    hostName: '101',
    label: 'ZGCAI Services',
    startedWhen: '16 分钟前',
    sessionId: 'abcdef123456',
    tr,
  })
  assert.equal(title, '结束「101：ZGCAI Services（16 分钟前开始 · #abcdef）」？')
}

// 6. Hosts.tsx & app.css structural and behavioral contracts:
//    - Inset grouped sections (Running, Shared, Hosts), Empty state, End-session confirmation
//    - No permanent × button in session rows; swipe-left + long-press + desktop ⋯ wired
//    - Host menu includes connect, newSession, edit, VS Code, delete
//    - Preserved features: AccessTierBadge, credential_unreadable, syncHostInstallHintMuted
{
  const hostsSrc = readSrc('../src/pages/Hosts.tsx')
  const appCss = readSrc('../src/styles/app.css')
  const i18nSrc = readSrc('../src/i18n.ts')

  // Section rendering
  assert.match(hostsSrc, /aria-labelledby="hosts-live-title"/)
  assert.match(hostsSrc, /aria-labelledby="hosts-list-title"/)
  assert.match(hostsSrc, /aria-labelledby="hosts-shared-title"/)
  assert.match(hostsSrc, /aria-labelledby="hosts-empty-title"/)
  assert.match(hostsSrc, /className="hosts-group"/)

  // Empty state: single-sentence explanation + primary Add Host CTA
  assert.match(hostsSrc, /t\('hosts\.empty\.short'\)/)
  assert.match(hostsSrc, /className="btn btn-primary" href="\/hosts\/new"/)

  // End session confirmation dialog (always confirmed, never direct delete, no permanent X on row)
  assert.match(hostsSrc, /<Confirm[\s\S]*body=\{t\('hosts\.closeSessionConfirm'\)\}[\s\S]*confirm=\{t\('hosts\.closeSession'\)\}[\s\S]*danger/)
  assert.match(hostsSrc, /await api\('DELETE', '\/api\/sessions\/' \+ s\.id\)/)
  assert.ok(!hostsSrc.includes('live-close'), 'session rows must not render a permanent × close button')

  // Touch gestures (swipe-left + long-press) and desktop/tablet ⋯ menu
  assert.match(hostsSrc, /className="hosts-swipe-end"/)
  assert.match(hostsSrc, /LONG_PRESS_MS/)
  assert.match(hostsSrc, /className="icon-btn hosts-row-more"/)
  assert.match(hostsSrc, /t\('hosts\.newSession'\)/)
  assert.match(hostsSrc, /<DeleteHostAlert/)
  assert.match(hostsSrc, /<AccessTierBadge/)
  assert.match(hostsSrc, /h\.credential_unreadable/)
  assert.match(hostsSrc, /syncHostInstallHintMuted\(item\.id, !!item\.install_hints_muted, hintSeq\)/)

  // CSS contracts: inset divider starting from text, neutral non-monospace subtitle, 720px max-width, 44x44 add button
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
}

console.log('hosts-home: all tests passed')
