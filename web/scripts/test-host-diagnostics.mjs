import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}, jsx = false) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  const preamble = jsx ? `const React = globalThis.__TEST_REACT__\n` : ''
  return `data:text/javascript;base64,${Buffer.from(preamble + outputText).toString('base64')}`
}

globalThis.__TEST_REACT__ = React
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const diagLogicUrl = loadTs('../src/terminal/hostDiagnostics.ts')
const diagLogic = await import(diagLogicUrl)
const onboardingLogicUrl = loadTs('../src/terminal/onboardingLogic.ts')

// Stubs for HostDiagnosticsPanel dependencies.
const lucideStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
const mk = (name) => (props) => React.createElement('span', { className: 'icon-' + name, ...props })
export const Bot = mk('bot')
export const Check = mk('check')
export const ChevronLeft = mk('chevron-left')
export const ChevronRight = mk('chevron-right')
export const Columns2 = mk('columns')
export const Copy = mk('copy')
export const Database = mk('database')
export const Download = mk('download')
export const Info = mk('info')
export const Layers = mk('layers')
export const RefreshCw = mk('refresh')
export const Settings2 = mk('settings')
export const TriangleAlert = mk('alert')
export const Zap = mk('zap')
`,
).toString('base64')}`

const apiStubUrl = `data:text/javascript;base64,${Buffer.from(
  `export const api = async () => ({})
export const authGen = () => 0
export const errorText = (e) => String(e)
export const onAuthChange = () => () => {}
`,
).toString('base64')}`

const loadRetryStubUrl = `data:text/javascript;base64,${Buffer.from(
  `export const bindLoadRetryBrowserEvents = () => () => {}
export const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, nextPollDelay: (ms) => ms, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false })
`,
).toString('base64')}`

const routerStubUrl = `data:text/javascript;base64,${Buffer.from(
  `export const navigate = () => {}
`,
).toString('base64')}`

const appLinkStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export function AppLink({ href, children, ...rest }) {
  return React.createElement('a', { href, ...rest }, children)
}
`,
).toString('base64')}`

const uiStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const copyText = async () => true
export const useToast = () => () => {}
export function BackButton({ href, onClick, ...rest }) { return React.createElement(href ? 'a' : 'button', { href, onClick, ...rest }) }
export function LoadError() { return React.createElement('div', null, 'load-error') }
`,
).toString('base64')}`

const pageTextStubUrl = `data:text/javascript;base64,${Buffer.from(
  `export const checkText = () => 'check-failed'
`,
).toString('base64')}`

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const R = globalThis.__TEST_REACT__
export default R
export const useCallback = R.useCallback
export const useEffect = R.useEffect
export const useRef = R.useRef
export const useState = R.useState
`,
).toString('base64')}`

const pageUrl = loadTs(
  '../src/pages/HostDiagnostics.tsx',
  {
    react: reactStubUrl,
    'lucide-react': lucideStubUrl,
    '../api': apiStubUrl,
    '../loadRetry': loadRetryStubUrl,
    '../i18n': i18nUrl,
    '../router': routerStubUrl,
    '../components/AppLink': appLinkStubUrl,
    '../components/ui': uiStubUrl,
    './pageText': pageTextStubUrl,
    '../terminal/hostDiagnostics': diagLogicUrl,
    '../terminal/onboardingLogic': onboardingLogicUrl,
  },
  true,
)
const { HostDiagnosticsPanel } = await import(pageUrl)

// 1. diagSummaryCounts, diagSummaryMessage, diagBadgeTone, and shouldAutoProbeHost.
{
  const counts = diagLogic.diagSummaryCounts({
    corrald_state: 'not_installed',
    items: [
      { feature: 'agents_convo', status: 'available' },
      { feature: 'tmux_panes', status: 'partial' },
      { feature: 'herdr_workbench', status: 'unavailable' },
      { feature: 'sqlite_convo', status: 'unavailable' },
      { feature: 'corrald_push', optional: true, status: 'not_enabled' },
      { feature: 'herdr_install', optional: true, status: 'not_configured' },
    ],
  })
  assert.deepEqual(counts, {
    available: 1,
    partial: 1,
    unavailable: 2,
    unknown: 0,
    neutral: 2,
    total: 6,
    coreAvailable: 1,
    corePartial: 1,
    coreUnavailable: 2,
    coreUnknown: 0,
    coreAttention: 3,
    coreTotal: 4,
  })
  assert.deepEqual(
    diagLogic.diagSummaryMessage({
      corrald_state: 'not_installed',
      items: [
        { feature: 'agents_convo', status: 'available' },
        { feature: 'tmux_panes', status: 'available' },
        { feature: 'herdr_workbench', status: 'available' },
        { feature: 'sqlite_convo', status: 'available' },
        { feature: 'corrald_push', optional: true, status: 'not_enabled' },
        { feature: 'herdr_install', optional: true, status: 'not_needed' },
      ],
    }),
    { key: 'hostDiag.summaryAllReady' },
  )
  assert.deepEqual(
    diagLogic.diagSummaryMessage({
      corrald_state: 'not_installed',
      items: [
        { feature: 'agents_convo', status: 'unknown' },
        { feature: 'tmux_panes', status: 'unknown' },
        { feature: 'herdr_workbench', status: 'unknown' },
        { feature: 'sqlite_convo', status: 'unknown' },
        { feature: 'corrald_push', optional: true, status: 'not_enabled' },
        { feature: 'herdr_install', optional: true, status: 'not_configured' },
      ],
    }),
    null,
  )
  assert.deepEqual(
    diagLogic.diagSummaryMessage({
      corrald_state: 'not_installed',
      items: [
        { feature: 'agents_convo', status: 'unknown' },
        { feature: 'tmux_panes', status: 'unknown' },
        { feature: 'herdr_workbench', status: 'available' },
        { feature: 'sqlite_convo', status: 'unknown' },
        { feature: 'corrald_push', optional: true, status: 'not_enabled' },
        { feature: 'herdr_install', optional: true, status: 'not_needed' },
      ],
    }),
    { key: 'hostDiag.summaryPending', params: { count: 3 } },
  )
  assert.equal(diagLogic.diagBadgeTone({ feature: 'agents_convo', status: 'available' }), 'is-ok')
  assert.equal(diagLogic.diagBadgeTone({ feature: 'tmux_panes', status: 'partial' }), 'is-warn')
  assert.equal(diagLogic.diagBadgeTone({ feature: 'sqlite_convo', status: 'unavailable' }), 'is-danger')
  assert.equal(diagLogic.diagBadgeTone({ feature: 'corrald_push', optional: true, status: 'not_enabled' }), '')
  assert.equal(diagLogic.diagBadgeTone({ feature: 'herdr_install', optional: true, status: 'not_needed' }), '')
  assert.equal(diagLogic.diagBadgeTone({ feature: 'herdr_install', optional: true, status: 'not_configured' }), '')
  // Even if an optional item ever carried 'unavailable', it must stay neutral.
  assert.equal(diagLogic.diagBadgeTone({ feature: 'corrald_push', optional: true, status: 'unavailable' }), '')

  assert.equal(diagLogic.shouldAutoProbeHost({ capabilities: null, diagnostics: { corrald_state: 'not_installed', needs_probe: true, items: [] } }), true)
  assert.equal(
    diagLogic.shouldAutoProbeHost({
      capabilities: { os: 'Linux', arch: 'amd64', tmux: 'installed', herdr: 'installed', checked_at: 1700000000 },
    }),
    true,
  )
  assert.equal(
    diagLogic.shouldAutoProbeHost({
      capabilities: {
        os: 'Linux',
        arch: 'amd64',
        proc_stat: 'readable',
        proc_environ: 'readable',
        python3: 'installed',
        in_container: 'no',
        is_wsl: 'no',
        tmux: 'installed',
        tmux_sessions: 'yes',
        herdr: 'installed',
        checked_at: 1700000000,
      },
      diagnostics: { corrald_state: 'not_installed', needs_probe: false, items: [] },
    }),
    false,
  )
}

// 2. pickAgentsEmptyDiagHint prioritizes open session hosts with primary_issue.
{
  const hosts = [
    {
      id: 1,
      name: 'mac-mini',
      diagnostics: {
        corrald_state: 'unsupported',
        primary_issue: { code: 'non_linux', params: { os: 'macOS' } },
        items: [],
      },
    },
    {
      id: 2,
      name: 'linux-prod',
      diagnostics: {
        corrald_state: 'running',
        items: [],
      },
    },
    {
      id: 3,
      name: 'hardened-box',
      diagnostics: {
        corrald_state: 'not_installed',
        primary_issue: { code: 'proc_stat_unreadable' },
        items: [],
      },
    },
  ]

  // Open session on hardened-box picks hardened-box over mac-mini.
  const h1 = diagLogic.pickAgentsEmptyDiagHint([{ host_id: 3 }], hosts)
  assert.deepEqual(h1, {
    hostId: 3,
    hostName: 'hardened-box',
    issue: { code: 'proc_stat_unreadable' },
  })

  // Open session on healthy single host still returns host link without issue.
  const h2 = diagLogic.pickAgentsEmptyDiagHint([{ host_id: 2 }], hosts)
  assert.deepEqual(h2, { hostId: 2, hostName: 'linux-prod' })

  // No open sessions picks first host with primary_issue.
  const h3 = diagLogic.pickAgentsEmptyDiagHint([], hosts)
  assert.deepEqual(h3, {
    hostId: 1,
    hostName: 'mac-mini',
    issue: { code: 'non_linux', params: { os: 'macOS' } },
  })

  // Empty host list returns null.
  assert.equal(diagLogic.pickAgentsEmptyDiagHint([], []), null)
}

// 3. pickConvoUnsupportedDiagHint handles unsupported and no_reader cases.
{
  const macHost = {
    id: 10,
    name: 'macbook',
    diagnostics: {
      corrald_state: 'unsupported',
      primary_issue: { code: 'non_linux', params: { os: 'macOS' } },
      items: [],
    },
  }
  assert.deepEqual(diagLogic.pickConvoUnsupportedDiagHint('unsupported', 'tmux', macHost), {
    hostId: 10,
    hostName: 'macbook',
    textKind: 'issue',
    code: 'non_linux',
    params: { os: 'macOS' },
  })

  const linuxPlainHost = {
    id: 11,
    name: 'dev-linux',
    diagnostics: {
      corrald_state: 'running',
      items: [
        {
          feature: 'sqlite_convo',
          status: 'unavailable',
          reason_code: 'python3_no_sqlite3',
          params: { cmd: 'apk add py3-sqlite3' },
        },
      ],
    },
  }
  assert.deepEqual(diagLogic.pickConvoUnsupportedDiagHint('unsupported', 'none', linuxPlainHost), {
    hostId: 11,
    hostName: 'dev-linux',
    textKind: 'issue',
    code: 'plain_session',
  })
  assert.deepEqual(diagLogic.pickConvoUnsupportedDiagHint('no_reader', 'herdr', linuxPlainHost), {
    hostId: 11,
    hostName: 'dev-linux',
    textKind: 'reason',
    code: 'python3_no_sqlite3',
    params: { cmd: 'apk add py3-sqlite3' },
  })
  // Non-diagnostic reasons return null.
  assert.equal(diagLogic.pickConvoUnsupportedDiagHint('no_agent', 'herdr', linuxPlainHost), null)
}

// 4. HostDiagnosticsPanel renders statuses, reasons, suggestions, notes, copyable command, and errors in zh & en.
{
  const sampleHost = {
    id: 42,
    name: 'alpine-box',
    address: '10.0.0.8',
    port: 22,
    username: 'dev',
    auth: 'key',
    capabilities: {
      os: 'Linux',
      arch: 'amd64',
      machine: 'x86_64',
      distro: 'alpine',
      proc_stat: 'readable',
      proc_environ: 'readable',
      tmux: 'installed',
      tmux_version: '2.8',
      tmux_sessions: 'no',
      herdr: 'missing',
      python3: 'installed',
      python3_version: '3.12.2',
      python3_sqlite3: 'missing',
      in_container: 'yes',
      is_wsl: 'no',
      checked_at: Math.floor(Date.now() / 1000) - 60,
    },
  }
  const sampleDiag = {
    checked_at: sampleHost.capabilities.checked_at,
    corrald_state: 'not_installed',
    primary_issue: { code: 'tmux_too_old', params: { version: '2.8', min_version: '3.0' } },
    notes: [{ code: 'in_container' }, { code: 'tmux_no_sessions' }],
    items: [
      { feature: 'agents_convo', status: 'available', reason_code: 'agents_ready' },
      {
        feature: 'tmux_panes',
        status: 'partial',
        reason_code: 'tmux_too_old',
        suggestion_code: 'upgrade_tmux_cmd',
        params: { version: '2.8', min_version: '3.0', cmd: 'apk add tmux' },
      },
      {
        feature: 'herdr_workbench',
        status: 'unavailable',
        reason_code: 'herdr_missing',
        suggestion_code: 'herdr_install_one_click',
      },
      {
        feature: 'sqlite_convo',
        status: 'unavailable',
        reason_code: 'python3_no_sqlite3',
        suggestion_code: 'install_python3_sqlite3_cmd',
        params: { version: '3.12.2', cmd: 'apk add py3-sqlite3' },
      },
      {
        feature: 'corrald_push',
        optional: true,
        status: 'not_enabled',
        reason_code: 'corrald_not_installed',
        suggestion_code: 'corrald_install',
      },
      {
        feature: 'herdr_install',
        optional: true,
        status: 'available',
        reason_code: 'herdr_install_supported',
        suggestion_code: 'herdr_install_ready_action',
        params: { os: 'Linux', arch: 'amd64' },
      },
    ],
  }

  i18n.setLang('zh-CN')
  const htmlZh = renderToStaticMarkup(
    React.createElement(HostDiagnosticsPanel, {
      host: sampleHost,
      diagnostics: sampleDiag,
      probeError: '连接超时',
      onRecheck: () => {},
      onCopyCommand: () => {},
    }),
  )
  assert.ok(htmlZh.includes('alpine-box'), 'zh renders host name')
  assert.ok(htmlZh.includes('重新检查'), 'zh renders recheck button')
  assert.ok(htmlZh.includes('3 项需要处理'), 'zh renders core attention summary')
  assert.ok(!htmlZh.includes('/6'), 'does not show /6 denominator')
  assert.ok(htmlZh.includes('class="sm-badge is-ok"'), 'reuses sm-badge class for available')
  assert.ok(htmlZh.includes('class="sm-badge is-warn"'), 'reuses sm-badge class for partial')
  assert.ok(htmlZh.includes('class="sm-badge is-danger"'), 'reuses sm-badge class for core unavailable')
  assert.ok(htmlZh.includes('class="sm-badge">未启用</span>'), 'optional corrald uses neutral sm-badge')
  assert.ok(!htmlZh.includes('host-diag-badge'), 'does not use custom host-diag-badge class')
  assert.ok(htmlZh.includes('apk add py3-sqlite3'), 'zh renders copyable sqlite3 command')
  assert.ok(htmlZh.includes('当前主机位于容器内'), 'zh renders container note')
  assert.ok(htmlZh.includes('连接超时'), 'zh renders probe error alert')
  assert.ok(htmlZh.includes('data-feature="sqlite_convo" data-status="unavailable"'), 'renders status attribute')
  assert.ok(htmlZh.includes('<details class="host-caps-group host-diag-details">'), 'detailed checks collapsed by default')
  assert.ok(htmlZh.includes('详细检查项（6）'), 'zh renders detailed checks count')
  assert.ok(htmlZh.includes('2 项不可用'), 'zh renders unavailable count on collapsed summary')
  assert.ok(!htmlZh.includes('hostDiag.'), 'zh has no untranslated hostDiag keys')

  i18n.setLang('en')
  const htmlEn = renderToStaticMarkup(
    React.createElement(HostDiagnosticsPanel, {
      host: sampleHost,
      diagnostics: sampleDiag,
      onRecheck: () => {},
    }),
  )
  assert.ok(htmlEn.includes('Check again'), 'en renders recheck button')
  assert.ok(htmlEn.includes('3 features need attention'), 'en renders core attention summary')
  assert.ok(htmlEn.includes('Detailed checks (6)'), 'en renders detailed checks count')
  assert.ok(htmlEn.includes('2 unavailable'), 'en renders unavailable count on collapsed summary')
  assert.ok(htmlEn.includes('apk add py3-sqlite3'), 'en renders sqlite3 command')
  assert.ok(htmlEn.includes('This host is inside a container'), 'en renders container note')
  assert.ok(!htmlEn.includes('hostDiag.'), 'en has no untranslated hostDiag keys')
}

// 4b. Auto-probe loading state shows loading card and does NOT render unchecked feature rows.
{
  const uncheckedHost = {
    id: 43,
    name: 'new-box',
    address: '10.0.0.9',
    port: 22,
    username: 'dev',
    auth: 'key',
    capabilities: null,
  }
  const uncheckedDiag = {
    needs_probe: true,
    corrald_state: 'not_installed',
    items: [
      { feature: 'agents_convo', status: 'unknown', reason_code: 'not_checked', suggestion_code: 'run_check' },
      { feature: 'tmux_panes', status: 'unknown', reason_code: 'not_checked', suggestion_code: 'run_check' },
    ],
  }
  i18n.setLang('zh-CN')
  const htmlLoading = renderToStaticMarkup(
    React.createElement(HostDiagnosticsPanel, {
      host: uncheckedHost,
      diagnostics: uncheckedDiag,
      probing: true,
      autoProbing: true,
      onRecheck: () => {},
    }),
  )
  assert.ok(htmlLoading.includes('正在探测主机能力…'), 'renders auto-probe loading lead')
  assert.ok(htmlLoading.includes('正在检查…'), 'renders checking state in header/button')
  assert.ok(!htmlLoading.includes('尚未检查'), 'does not show never-checked while auto-probing')
  assert.ok(!htmlLoading.includes('data-status="unknown"'), 'does not render a page of unchecked rows while loading')
}

// 4c. Legacy cache display after failed auto-probe preserves old fields, check time, and neutral optional badges.
{
  const legacyHost = {
    id: 44,
    name: 'legacy-box',
    address: '10.0.0.10',
    port: 2222,
    username: 'alice',
    auth: 'key',
    capabilities: {
      os: 'Linux',
      arch: 'amd64',
      machine: 'x86_64',
      distro: 'ubuntu',
      tmux: 'installed',
      tmux_version: '3.5a',
      herdr: 'installed',
      herdr_version: '0.9.5',
      agents: { claude: 'installed', codex: 'missing' },
      checked_at: Math.floor(Date.now() / 1000) - 3600,
    },
  }
  const legacyDiag = {
    checked_at: legacyHost.capabilities.checked_at,
    needs_probe: true,
    corrald_state: 'not_installed',
    items: [
      { feature: 'agents_convo', status: 'unknown', reason_code: 'legacy_probe', suggestion_code: 'run_check' },
      { feature: 'tmux_panes', status: 'unknown', reason_code: 'legacy_probe_tmux', suggestion_code: 'run_check', params: { version: '3.5a' } },
      { feature: 'herdr_workbench', status: 'available', reason_code: 'herdr_ready', params: { version: '0.9.5' } },
      { feature: 'sqlite_convo', status: 'unknown', reason_code: 'legacy_probe', suggestion_code: 'run_check' },
      { feature: 'corrald_push', optional: true, status: 'not_enabled', reason_code: 'corrald_not_installed', suggestion_code: 'corrald_install' },
      { feature: 'herdr_install', optional: true, status: 'not_needed', reason_code: 'herdr_already_installed', params: { version: '0.9.5' } },
    ],
  }
  i18n.setLang('zh-CN')
  const htmlLegacy = renderToStaticMarkup(
    React.createElement(HostDiagnosticsPanel, {
      host: legacyHost,
      diagnostics: legacyDiag,
      probing: false,
      probeError: '连不上这台主机。',
      onRecheck: () => {},
    }),
  )
  assert.ok(htmlLegacy.includes('上次检查：'), 'shows legacy check timestamp')
  assert.ok(!htmlLegacy.includes('尚未检查'), 'never shows never-checked when legacy cache exists')
  assert.ok(htmlLegacy.includes('3 项待检查'), 'shows pending core items count')
  assert.ok(htmlLegacy.includes('连不上这台主机。'), 'shows auto-probe failure reason')
  assert.ok(htmlLegacy.includes('Linux · amd64 · ubuntu'), 'shows cached os/arch/distro')
  assert.ok(htmlLegacy.includes('3.5a'), 'shows cached tmux version')
  assert.ok(htmlLegacy.includes('0.9.5'), 'shows cached herdr version')
  assert.ok(htmlLegacy.includes('Claude Code'), 'shows cached agent CLIs')
  assert.ok(htmlLegacy.includes('class="sm-badge">无需安装</span>'), 'shows neutral not-needed badge for installed herdr')
  assert.ok(!htmlLegacy.includes('is-danger'), 'no red danger badges for legacy cache + optional items')
  assert.ok(!htmlLegacy.includes('CORRAL_HERDR_DIR'), 'no install suggestion when herdr already installed')
}

// 4d. All core features ready with optional items unenabled/not_needed shows all-ready summary.
{
  const healthyHost = {
    id: 45,
    name: 'healthy-box',
    address: '10.0.0.11',
    port: 22,
    username: 'alice',
    auth: 'key',
    capabilities: {
      os: 'Linux',
      arch: 'amd64',
      proc_stat: 'readable',
      proc_environ: 'readable',
      tmux: 'installed',
      tmux_version: '3.5a',
      tmux_sessions: 'yes',
      herdr: 'installed',
      herdr_version: '0.9.5',
      python3: 'installed',
      python3_version: '3.12.15',
      python3_sqlite3: 'installed',
      in_container: 'yes',
      is_wsl: 'no',
      checked_at: Math.floor(Date.now() / 1000) - 5,
    },
  }
  const healthyDiag = {
    checked_at: healthyHost.capabilities.checked_at,
    needs_probe: false,
    corrald_state: 'not_installed',
    items: [
      { feature: 'agents_convo', status: 'available', reason_code: 'agents_ready' },
      { feature: 'tmux_panes', status: 'available', reason_code: 'tmux_ready', params: { version: '3.5a' } },
      { feature: 'herdr_workbench', status: 'available', reason_code: 'herdr_ready', params: { version: '0.9.5' } },
      { feature: 'sqlite_convo', status: 'available', reason_code: 'sqlite_convo_ready', params: { version: '3.12.15' } },
      { feature: 'corrald_push', optional: true, status: 'not_enabled', reason_code: 'corrald_not_installed', suggestion_code: 'corrald_install' },
      { feature: 'herdr_install', optional: true, status: 'not_needed', reason_code: 'herdr_already_installed', params: { version: '0.9.5' } },
    ],
  }
  i18n.setLang('zh-CN')
  const htmlHealthyZh = renderToStaticMarkup(
    React.createElement(HostDiagnosticsPanel, { host: healthyHost, diagnostics: healthyDiag, onRecheck: () => {} }),
  )
  assert.ok(htmlHealthyZh.includes('核心功能全部可用'), 'zh shows all-core-ready summary')
  assert.ok(htmlHealthyZh.includes('详细检查项（6）'), 'zh renders detailed checks count when healthy')
  assert.ok(!htmlHealthyZh.includes('项不可用'), 'healthy host hides unavailable badge on collapsed summary')
  assert.ok(!htmlHealthyZh.includes('is-danger'), 'healthy host has zero danger badges')

  i18n.setLang('en')
  const htmlHealthyEn = renderToStaticMarkup(
    React.createElement(HostDiagnosticsPanel, { host: healthyHost, diagnostics: healthyDiag, onRecheck: () => {} }),
  )
  assert.ok(htmlHealthyEn.includes('All core features ready'), 'en shows all-core-ready summary')
  assert.ok(htmlHealthyEn.includes('Detailed checks (6)'), 'en renders detailed checks count when healthy')
  assert.ok(!htmlHealthyEn.includes('unavailable'), 'healthy host hides unavailable badge in en')
}

// 5. Every reason/suggestion/note/issue code referenced in Go host_diag.go exists in both zh and en i18n.
{
  const goSrc = readFileSync(fileURLToPath(new URL('../../internal/web/host_diag.go', import.meta.url)), 'utf8')
  const checkMatches = (rx, prefix) => {
    for (const m of goSrc.matchAll(rx)) {
      const code = m[1]
      const key = prefix + code
      assert.equal(i18n.hasKey(key), true, `missing i18n key ${key}`)
      i18n.setLang('zh-CN')
      assert.ok(i18n.t(key).length > 0, `empty zh translation for ${key}`)
      i18n.setLang('en')
      assert.ok(i18n.t(key).length > 0, `empty en translation for ${key}`)
    }
  }
  checkMatches(/ReasonCode:\s*"([a-z0-9_]+)"/g, 'hostDiag.reason.')
  checkMatches(/SuggestionCode:\s*"([a-z0-9_]+)"/g, 'hostDiag.suggest.')
  checkMatches(/append\(notes,\s*store\.HostDiagIssue\{Code:\s*"([a-z0-9_]+)"\}/g, 'hostDiag.note.')
  const piStart = goSrc.indexOf('func evalPrimaryIssue(')
  const piSrc = goSrc.slice(piStart, goSrc.indexOf('\nfunc ', piStart + 1))
  for (const m of piSrc.matchAll(/Code:\s*"([a-z0-9_]+)"/g)) {
    const key = 'hostDiag.issue.' + m[1]
    assert.equal(i18n.hasKey(key), true, `missing i18n key ${key}`)
    i18n.setLang('zh-CN')
    assert.ok(i18n.t(key).length > 0, `empty zh translation for ${key}`)
    i18n.setLang('en')
    assert.ok(i18n.t(key).length > 0, `empty en translation for ${key}`)
  }
}

console.log('test-host-diagnostics: ok')
