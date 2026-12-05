import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript'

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

// Stubs for HostDiagnosticsPanel dependencies.
const lucideStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
const mk = (name) => (props) => React.createElement('span', { className: 'icon-' + name, ...props })
export const Bot = mk('bot')
export const Check = mk('check')
export const ChevronLeft = mk('chevron-left')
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
export const errorText = (e) => String(e)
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
export const useState = R.useState
`,
).toString('base64')}`

const pageUrl = loadTs(
  '../src/pages/HostDiagnostics.tsx',
  {
    react: reactStubUrl,
    'lucide-react': lucideStubUrl,
    '../api': apiStubUrl,
    '../i18n': i18nUrl,
    '../router': routerStubUrl,
    '../components/AppLink': appLinkStubUrl,
    '../components/ui': uiStubUrl,
    './pageText': pageTextStubUrl,
    '../terminal/hostDiagnostics': diagLogicUrl,
  },
  true,
)
const { HostDiagnosticsPanel } = await import(pageUrl)

// 1. diagSummaryCounts aggregates statuses accurately.
{
  const counts = diagLogic.diagSummaryCounts({
    corrald_state: 'not_installed',
    items: [
      { feature: 'agents_convo', status: 'available' },
      { feature: 'tmux_panes', status: 'partial' },
      { feature: 'herdr_workbench', status: 'unavailable' },
      { feature: 'sqlite_convo', status: 'unavailable' },
      { feature: 'corrald_push', status: 'unknown' },
      { feature: 'herdr_install', status: 'available' },
    ],
  })
  assert.deepEqual(counts, { available: 2, partial: 1, unavailable: 2, unknown: 1, total: 6 })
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
        status: 'unavailable',
        reason_code: 'corrald_not_installed',
        suggestion_code: 'corrald_install',
      },
      {
        feature: 'herdr_install',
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
  assert.ok(htmlZh.includes('2/6 项可用'), 'zh renders ready summary count')
  assert.ok(htmlZh.includes('apk add py3-sqlite3'), 'zh renders copyable sqlite3 command')
  assert.ok(htmlZh.includes('当前主机位于容器内'), 'zh renders container note')
  assert.ok(htmlZh.includes('连接超时'), 'zh renders probe error alert')
  assert.ok(htmlZh.includes('data-feature="sqlite_convo" data-status="unavailable"'), 'renders status attribute')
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
  assert.ok(htmlEn.includes('2/6 ready'), 'en renders ready summary count')
  assert.ok(htmlEn.includes('apk add py3-sqlite3'), 'en renders sqlite3 command')
  assert.ok(htmlEn.includes('This host is inside a container'), 'en renders container note')
  assert.ok(!htmlEn.includes('hostDiag.'), 'en has no untranslated hostDiag keys')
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
