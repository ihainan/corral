import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

function readSrc(relPath) {
  return readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
}

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const accessHint = await import(loadTs('../src/terminal/accessHint.ts'))
const herdrLogic = await import(loadTs('../src/terminal/herdrInstallLogic.ts'))
const diagLogic = await import(loadTs('../src/terminal/hostDiagnostics.ts'))
const convoLocate = await import(loadTs('../src/terminal/convoLocateState.ts'))
const newAgentPolicy = await import(loadTs('../src/terminal/newAgentPolicy.ts'))
const tmuxRowStubUrl = `data:text/javascript;base64,${Buffer.from('export const usefulSessionTitle = () => ""\n').toString('base64')}`
const hostsLogic = await import(loadTs('../src/pages/hostsLogic.ts', { '../terminal/tmuxRow': tmuxRowStubUrl }))
const corraldLogic = await import(loadTs('../src/corraldLogic.ts'))
const pageText = await import(loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl }))

// B20: Respect saved persistence preference when capabilities are unknown;
// only use auto_new when no preference is set (or preferred mux is missing and fallback is unknown).
{
  const base = {
    id: 1,
    name: 'box',
    address: '10.0.0.1',
    port: 22,
    username: 'alice',
    auth: 'key',
    credential_id: 1,
    jump_host_id: null,
    persistence: 'tmux',
    tmux_session: '',
    herdr_session: '',
    created_at: 1,
    updated_at: 1,
    last_connected_at: 1,
    version: 1,
  }
  // Saved persistence=tmux keeps tmux_new when capabilities are unknown.
  assert.deepEqual(hostsLogic.newSessionChoiceForHost({ ...base, capabilities: undefined }), { kind: 'tmux_new' })
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, capabilities: { tmux: 'unknown', herdr: 'unknown' } }),
    { kind: 'tmux_new' },
  )
  // Saved persistence=herdr keeps herdr_new when capabilities are unknown.
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, persistence: 'herdr', capabilities: undefined }),
    { kind: 'herdr_new' },
  )
  // Without an explicit preference and unknown capabilities, use auto_new.
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, persistence: '', capabilities: undefined }),
    { kind: 'auto_new' },
  )
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, persistence: '', capabilities: { tmux: 'unknown', herdr: 'unknown' } }),
    { kind: 'auto_new' },
  )
  assert.equal(hostsLogic.newSessionLabelKey({ kind: 'auto_new' }), 'hosts.newSession')
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, capabilities: { tmux: 'missing', herdr: 'installed' } }),
    { kind: 'herdr_new' },
  )
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, capabilities: { tmux: 'missing', herdr: 'unknown' } }),
    { kind: 'auto_new' },
  )
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, capabilities: { tmux: 'missing', herdr: 'broken' } }),
    { kind: 'shell' },
  )
}

// B21: Unsaved connection edits block remote Tools actions and confirm dialogs use backend target.
{
  const saved = { address: '10.0.0.1', port: '22', username: 'alice', auth: 'key', credentialId: 1, jumpId: null, tmuxSocket: '' }
  assert.equal(pageText.hasUnsavedHostConnectionChanges(saved, { ...saved }), false)
  assert.equal(pageText.hasUnsavedHostConnectionChanges(saved, { ...saved, port: '' }), false)
  assert.equal(pageText.hasUnsavedHostConnectionChanges(saved, { ...saved, address: '10.0.0.2' }), true)
  assert.equal(pageText.hasUnsavedHostConnectionChanges(saved, { ...saved, port: '2222' }), true)
  assert.equal(pageText.hasUnsavedHostConnectionChanges(saved, { ...saved, username: 'bob' }), true)
  assert.equal(pageText.hasUnsavedHostConnectionChanges(saved, { ...saved, auth: 'ask' }), true)
  assert.equal(pageText.hasUnsavedHostConnectionChanges(saved, { ...saved, tmuxSocket: 'dev' }), true)
  const hostEditSrc = readSrc('../src/pages/HostEdit.tsx')
  assert.match(hostEditSrc, /unsavedConnChanges=\{hasUnsavedConnChanges\}/)
  assert.match(hostEditSrc, /host\.toolsUnsavedWarning/)
  const herdrDlgSrc = readSrc('../src/components/HerdrInstallDialog.tsx')
  assert.match(herdrDlgSrc, /const effectiveTarget = status\?\.target \|\| hostTarget/)
  assert.match(herdrDlgSrc, /const effectiveVersion = expectedVersion \?\? status\?\.version/)
  assert.match(herdrDlgSrc, /expected_version: effectiveVersion/)
  // All frontend entry points pass expectedVersion when opening HerdrInstallDialog.
  assert.match(readSrc('../src/pages/OpenPicker.tsx'), /expectedVersion=\{host\.version\}/)
  assert.match(readSrc('../src/pages/Terminal.tsx'), /expectedVersion=\{hostMeta\?\.version\}/)
  assert.match(readSrc('../src/terminal/newAgent.tsx'), /expectedVersion=\{inlineInstallHost\.version\}/)
  assert.match(readSrc('../src/pages/AgentsChat.tsx'), /expectedVersion=\{installHerdrHost\.version\}/)
  assert.match(readSrc('../src/components/AccessTierBadge.tsx'), /expectedVersion=\{ctx\.hostVersion\}/)
}

// B22 & B23: Tools tab shows failure reason inline and distinguishes SSH login OK vs probe failure.
{
  const hostEditSrc = readSrc('../src/pages/HostEdit.tsx')
  assert.match(hostEditSrc, /inlineReason/)
  assert.match(hostEditSrc, /onFixField/)
  i18n.setLang('zh-CN')
  assert.ok(pageText.probeStatusText({ ok: true, login_tested: true, probe_status: 'failed', probe_reason: 'timeout' })?.includes('超时'))
  assert.ok(pageText.probeStatusText({ ok: true, login_tested: true, probe_status: 'partial' })?.includes('部分'))
  assert.equal(pageText.probeStatusText({ ok: true, login_tested: true, probe_status: 'ok' }), null)
  i18n.setLang('en')
  assert.ok(pageText.probeStatusText({ ok: true, login_tested: true, probe_status: 'failed', probe_reason: 'timeout' })?.includes('timed out'))
}

// B24 & B25: Ask-password host offers open-terminal path; diagnostics/enable_corrald go to ?tab=tools; HostEdit passes onOpenHerdr.
{
  const diagSrc = readSrc('../src/pages/HostDiagnostics.tsx')
  assert.match(diagSrc, /\/hosts\/\$\{host\.id\}\/edit\?tab=tools/)
  const badgeSrc = readSrc('../src/components/AccessTierBadge.tsx')
  assert.match(badgeSrc, /goHostSettings\(item\.action === 'enable_corrald' \? 'tools' : undefined\)/)
  assert.match(badgeSrc, /onOpenHerdr=\{onOpenHerdr\}/)
  assert.match(badgeSrc, /hostCaps\.openTerminalToCheck/)
  const hostEditSrc = readSrc('../src/pages/HostEdit.tsx')
  assert.match(hostEditSrc, /onOpenHerdr=\{savedHost \? \(\) => hostConnect\.connect\(savedHost, \{ kind: 'herdr_new' \}\) : undefined\}/)
}

// B26: Diagnostics with zero installed agents is NOT "All core features ready".
{
  const diag = {
    corrald_state: 'not_installed',
    items: [
      { feature: 'agents_convo', status: 'available' },
      { feature: 'agent_clis', status: 'unavailable', reason_code: 'agents_none_installed' },
      { feature: 'tmux_panes', status: 'available' },
      { feature: 'herdr_workbench', status: 'available' },
      { feature: 'sqlite_convo', status: 'available' },
      { feature: 'sftp', status: 'available' },
      { feature: 'streamlocal', status: 'available' },
      { feature: 'corrald_push', optional: true, status: 'not_enabled' },
      { feature: 'herdr_install', optional: true, status: 'not_needed' },
    ],
  }
  const msg = diagLogic.diagSummaryMessage(diag)
  assert.deepEqual(msg, { key: 'hostDiag.summaryAttentionOne', params: { count: 1 } })
}

// B27 & B30: macOS/FreeBSD, old tmux (<3.0), and broken herdr are downgraded to Basic / unavailable.
{
  assert.equal(
    accessHint.hostExperienceLevel({ auth: 'key', capabilities: { os: 'Darwin', tmux: 'installed', tmux_version: '3.4', herdr: 'missing' } }),
    'basic',
  )
  assert.equal(
    accessHint.hostExperienceLevel({ auth: 'key', capabilities: { os: 'FreeBSD', tmux: 'installed', tmux_version: '3.4', herdr: 'missing' } }),
    'basic',
  )
  assert.equal(
    accessHint.hostExperienceLevel({ auth: 'key', capabilities: { os: 'Linux', proc_stat: 'readable', tmux: 'installed', tmux_version: '2.9a', herdr: 'missing' } }),
    'basic',
  )
  assert.equal(
    accessHint.hostExperienceLevel({ auth: 'key', capabilities: { os: 'Linux', proc_stat: 'readable', tmux: 'missing', herdr: 'broken' } }),
    'basic',
  )
  // Legacy / version-unknown herdr=installed is treated as installed, not broken.
  assert.equal(
    accessHint.hostExperienceLevel({ auth: 'key', capabilities: { os: 'Linux', proc_stat: 'readable', tmux: 'missing', herdr: 'installed', herdr_version: '' } }),
    'standard',
  )
  assert.equal(
    accessHint.hostExperienceLevel({ auth: 'key', corrald_running: true, capabilities: { os: 'Linux', proc_stat: 'readable', tmux: 'missing', herdr: 'installed', herdr_version: '' } }),
    'full',
  )
  assert.equal(
    accessHint.hostExperienceLevel({ auth: 'key', capabilities: { os: 'Linux', proc_stat: 'readable', tmux: 'installed', tmux_version: '3.4', herdr: 'missing' } }),
    'standard',
  )
  const macItems = accessHint.tierMissingItems({ level: 'basic', auth: 'key', os: 'Darwin', tmux: 'installed', herdr: 'missing' })
  assert.deepEqual(macItems.map((x) => x.id), ['non_linux'])
  const oldTmuxItems = accessHint.tierMissingItems({ level: 'basic', auth: 'key', os: 'Linux', proc_stat: 'readable', tmux: 'installed', tmux_version: '2.9a', herdr: 'missing' })
  assert.deepEqual(oldTmuxItems.map((x) => x.id), ['tmux_too_old'])
  const brokenHerdrItems = accessHint.tierMissingItems({ level: 'basic', auth: 'key', os: 'Linux', proc_stat: 'readable', tmux: 'missing', herdr: 'broken' })
  assert.deepEqual(brokenHerdrItems.map((x) => x.id), ['herdr_broken'])
  assert.equal(herdrLogic.shouldOfferHerdrInstall({ herdr: 'broken' }), true)
  assert.equal(herdrLogic.shouldOfferHerdrInstall({ herdr: 'installed', herdr_version: '' }), false)
}

// B28: Standard tier tmux copy matches docs/hosts.md (does not claim approval cards or push alerts are missing).
{
  for (const lang of ['zh-CN', 'en']) {
    i18n.setLang(lang)
    const noHerdr = i18n.t('access.missing.noHerdr')
    const tmuxOnHerdr = i18n.t('access.missing.tmuxOnHerdrHost')
    assert.ok(!noHerdr.includes('提问要回终端回答'), `stale zh copy in noHerdr: ${noHerdr}`)
    assert.ok(!noHerdr.includes('must be answered in the terminal'), `stale en copy in noHerdr: ${noHerdr}`)
    assert.ok(!tmuxOnHerdr.includes('推送只有响铃'), `stale zh copy in tmuxOnHerdrHost: ${tmuxOnHerdr}`)
    assert.ok(!tmuxOnHerdr.includes('bell alerts only'), `stale en copy in tmuxOnHerdrHost: ${tmuxOnHerdr}`)
  }
}

// B35: plainOnlyNeedsMuxInstall prevents "Reopen in tmux or herdr" when neither mux is installed.
{
  assert.equal(
    accessHint.plainOnlyNeedsMuxInstall(
      [{ host_id: 1, persistence: 'none', no_mux: true }],
      [{ id: 1, capabilities: { tmux: 'missing', herdr: 'missing' } }],
    ),
    true,
  )
  assert.equal(
    accessHint.plainOnlyNeedsMuxInstall(
      [{ host_id: 1, persistence: 'none', no_mux: false }],
      [{ id: 1, capabilities: { tmux: 'installed', herdr: 'missing' } }],
    ),
    false,
  )
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(agentsChatSrc, /!plainOnlyNeedsMuxInstall\(sessions, emptyHosts\)/)
}

// B37 & B38: Zero agents shows server install guides + Re-check; Pi-only does not claim Pi is missing.
{
  const piOnly = newAgentPolicy.resolveHostAgentKinds({
    claude: 'missing',
    codex: 'missing',
    opencode: 'missing',
    agy: 'missing',
    devin: 'missing',
    pi: 'installed',
  })
  assert.deepEqual(piOnly, { kinds: [], known: true, unknownKinds: [], piInstalled: true })
  const allMissing = newAgentPolicy.resolveHostAgentKinds({
    claude: 'missing',
    codex: 'missing',
    opencode: 'missing',
    agy: 'missing',
    devin: 'missing',
    pi: 'missing',
  })
  assert.deepEqual(allMissing, { kinds: [], known: true, unknownKinds: [], piInstalled: false })
  assert.ok(newAgentPolicy.AGENT_INSTALL_GUIDES.length >= 3)
  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
  assert.match(newAgentSrc, /newAgent\.piOnlyInstalled/)
  assert.match(newAgentSrc, /newAgent\.recheck/)
  assert.match(newAgentSrc, /AGENT_INSTALL_GUIDES/)
}

// B41: Missing python3 sqlite3 module maps cleanly to convo.noSqlite3 and diag hint without retry loop.
{
  assert.deepEqual(convoLocate.convoNoneCopy('no_sqlite3'), { key: 'convo.noSqlite3' })
  const hint = diagLogic.pickConvoUnsupportedDiagHint('no_sqlite3', 'tmux', {
    id: 5,
    name: 'alpine-box',
    diagnostics: { corrald_state: 'not_installed', items: [] },
  })
  assert.equal(hint?.code, 'python3_no_sqlite3')
}

// B42 & B44: SFTP unavailable & streamlocal unavailable mapped consistently across all flows.
{
  assert.equal(herdrLogic.herdrErrorKey('sftp_unavailable'), 'herdrInstall.err.sftpUnavailable')
  assert.equal(corraldLogic.corraldFailureKind('sftp_unavailable'), 'sftp_unavailable')
  assert.equal(corraldLogic.corraldFailureKind('streamlocal_unavailable'), 'streamlocal_unavailable')
  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
  assert.match(newAgentSrc, /err\.code === 'sftp_unavailable'/)
}

// B45 & B46: Initial status load error is separate from install failure; poll warning appears after 3 failures.
{
  assert.equal(herdrLogic.classifyHerdrInstallView(null, { loadFailed: true }), 'load_error')
  assert.equal(herdrLogic.classifyHerdrInstallView({ available: true, state: 'failed', error: 'auth_failed' }), 'error')
  assert.equal(herdrLogic.shouldShowHerdrPollWarning(0), false)
  assert.equal(herdrLogic.shouldShowHerdrPollWarning(2), false)
  assert.equal(herdrLogic.shouldShowHerdrPollWarning(3), true)
  const dlgSrc = readSrc('../src/components/HerdrInstallDialog.tsx')
  assert.match(dlgSrc, /view === 'load_error'/)
  assert.match(dlgSrc, /fetchStatus\(\{ manual: true \}\)/)
  assert.match(dlgSrc, /herdrInstall\.pollFailed/)
}

// B48: No one-click herdr offer when gateway lacks binary; unknown distro gives multi-manager tmux command.
{
  assert.equal(herdrLogic.shouldOfferHerdrInstall({ herdr: 'missing' }, { gatewayAvailable: false }), false)
  assert.equal(herdrLogic.shouldOfferHerdrInstall({ herdr: 'missing' }, { diagHerdrInstallStatus: 'not_configured' }), false)
  assert.equal(herdrLogic.shouldOfferHerdrInstall({ herdr: 'missing' }, { gatewayAvailable: true }), true)
  const cmd = accessHint.tmuxInstallCommand('Linux', '')
  assert.ok(cmd.includes('apt') && cmd.includes('dnf') && cmd.includes('apk'))
}

// B51, D21, D22: corrald_needs_session i18n, admin-disabled hides enable_corrald, no opaque "现有方式".
{
  const stdWithAdminDisabled = accessHint.tierMissingItems({
    level: 'standard',
    auth: 'key',
    os: 'Linux',
    proc_stat: 'readable',
    herdr: 'installed',
    herdr_version: '0.9.5',
    corrald_running: false,
    corrald_admin_disabled: true,
  })
  assert.equal(stdWithAdminDisabled.some((x) => x.action === 'enable_corrald'), false)

  i18n.setLang('zh-CN')
  assert.ok(i18n.t('error.corrald_needs_session').includes('终端会话'))
  for (const k of [
    'corrald.state.runningDegraded',
    'corrald.state.pausedDesc',
    'corrald.state.lostDesc',
    'corrald.state.errorDescGeneric',
    'corrald.state.incompatible',
  ]) {
    const val = i18n.t(k)
    assert.ok(!val.includes('现有方式'), `opaque 现有方式 still in ${k}: ${val}`)
    assert.ok(val.includes('SSH'), `expected SSH explanation in ${k}: ${val}`)
  }
  i18n.setLang('en')
  assert.ok(i18n.t('error.corrald_needs_session').toLowerCase().includes('terminal session'))
}

console.log('test-ux12-env: all tests passed')
