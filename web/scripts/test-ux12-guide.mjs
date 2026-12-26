// Regression tests for ux12 first-run onboarding guide & D04, D07, D16, D17, D34.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}) {
  let code = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    code = code.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }
globalThis.window = { location: { origin: 'https://corral.example' } }

const i18nUrl = loadTs('../src/i18n.ts')
const onboardingUrl = loadTs('../src/terminal/onboardingLogic.ts')
const openPickerUrl = loadTs('../src/terminal/openPickerLogic.ts')
const renamePolicyUrl = loadTs('../src/terminal/sessionRenamePolicy.ts')
const tmuxRowStubUrl = `data:text/javascript;base64,${Buffer.from('export function usefulSessionTitle(s){return s||""}').toString('base64')}`
const hostsLogicUrl = loadTs('../src/pages/hostsLogic.ts', { '../terminal/tmuxRow': tmuxRowStubUrl })

const i18n = await import(i18nUrl)
const onboarding = await import(onboardingUrl)
const openPicker = await import(openPickerUrl)
const renamePolicy = await import(renamePolicyUrl)
const hostsLogic = await import(hostsLogicUrl)

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

// ----------------------------------------------------------------------------
// 1. Onboarding checklist state machine (5 steps computed from real data)
// ----------------------------------------------------------------------------
{
  // Loading (hosts === null) -> hidden, does not flash empty checklist.
  const loading = onboarding.computeOnboardingChecklist({
    hosts: null,
    sessions: [],
    pushEnabled: false,
    dismissed: false,
  })
  assert.equal(loading.visible, false)

  // Zero hosts -> Step 1 (add_host) active, visible unless permanently dismissed.
  const zero = onboarding.computeOnboardingChecklist({
    hosts: [],
    sessions: [],
    pushEnabled: false,
    dismissed: false,
  })
  assert.equal(zero.visible, true)
  assert.equal(zero.currentStepId, 'add_host')
  assert.equal(zero.completedCoreCount, 0)
  assert.equal(zero.nextAction.kind, 'add_host')
  assert.equal(zero.steps.length, 5)
  assert.equal(zero.steps[4].id, 'enable_push')
  assert.equal(zero.steps[4].optional, true)
  assert.equal(zero.steps[0].state, 'current')

  // Permanently dismissed -> hidden; forceShow (reopened from Help) -> visible.
  const dismissedZero = onboarding.computeOnboardingChecklist({
    hosts: [],
    sessions: [],
    pushEnabled: false,
    dismissed: true,
  })
  assert.equal(dismissedZero.visible, false)
  const reopened = onboarding.computeOnboardingChecklist({
    hosts: [],
    sessions: [],
    pushEnabled: false,
    dismissed: true,
    forceShow: true,
  })
  assert.equal(reopened.visible, true)

  // Host added, unchecked readiness -> Step 2 (readiness) active with open_readiness.
  const uncheckedHost = {
    id: 1,
    name: 'dev-1',
    auth: 'key',
    capabilities: null,
    diagnostics: {
      corrald_state: 'not_installed',
      needs_probe: true,
      items: [],
      readiness: [
        { id: 'terminal', status: 'available', reason_code: 'terminal_ready' },
        { id: 'files', status: 'unknown', reason_code: 'not_checked', next_action: 'run_check' },
        { id: 'persistence', status: 'unknown', reason_code: 'not_checked', next_action: 'run_check' },
        { id: 'agent_detect', status: 'unknown', reason_code: 'not_checked', next_action: 'run_check' },
        { id: 'convo_read', status: 'unknown', reason_code: 'not_checked', next_action: 'run_check' },
        { id: 'live_updates', status: 'unknown', reason_code: 'not_checked', next_action: 'run_check' },
      ],
    },
  }
  const step2Unchecked = onboarding.computeOnboardingChecklist({
    hosts: [uncheckedHost],
    sessions: [],
    pushEnabled: false,
    dismissed: false,
  })
  assert.equal(step2Unchecked.currentStepId, 'readiness')
  assert.equal(step2Unchecked.completedCoreCount, 1)
  assert.equal(step2Unchecked.nextAction.kind, 'open_readiness')
  assert.equal(step2Unchecked.nextAction.hostId, 1)

  // Host checked, lacks herdr & tmux, gateway bundles herdr -> Step 2 offers install_herdr.
  const noMuxHost = {
    id: 2,
    name: 'bare-box',
    auth: 'key',
    capabilities: { tmux: 'missing', herdr: 'missing', os: 'linux', proc_stat: 'readable', checked_at: 1700000000 },
    diagnostics: {
      corrald_state: 'not_installed',
      items: [],
      readiness: [
        { id: 'terminal', status: 'available', reason_code: 'terminal_ready' },
        { id: 'files', status: 'available', reason_code: 'sftp_ready' },
        { id: 'persistence', status: 'unavailable', reason_code: 'agents_no_mux', next_action: 'install_herdr' },
        { id: 'agent_detect', status: 'unavailable', reason_code: 'agents_no_mux', next_action: 'install_herdr' },
        { id: 'convo_read', status: 'available', reason_code: 'convo_ready' },
        { id: 'live_updates', status: 'not_enabled', reason_code: 'corrald_not_installed' },
      ],
    },
  }
  const step2NoMux = onboarding.computeOnboardingChecklist({
    hosts: [noMuxHost],
    sessions: [],
    pushEnabled: false,
    dismissed: false,
    gatewayHerdrAvailable: true,
  })
  assert.equal(step2NoMux.currentStepId, 'readiness')
  assert.equal(step2NoMux.nextAction.kind, 'install_herdr')
  const step2NoMuxNoGw = onboarding.computeOnboardingChecklist({
    hosts: [noMuxHost],
    sessions: [],
    pushEnabled: false,
    dismissed: false,
    gatewayHerdrAvailable: false,
  })
  assert.equal(step2NoMuxNoGw.nextAction.kind, 'open_readiness')

  // Host has tmux ready (no herdr) -> readiness DONE, Step 3 opens tmux (never pushes herdr install).
  const tmuxHost = {
    id: 3,
    name: 'tmux-box',
    auth: 'key',
    capabilities: { tmux: 'installed', tmux_version: '3.4', herdr: 'missing', os: 'linux', proc_stat: 'readable', checked_at: 1700000000 },
    diagnostics: {
      corrald_state: 'not_installed',
      items: [],
      readiness: [
        { id: 'terminal', status: 'available', reason_code: 'terminal_ready' },
        { id: 'files', status: 'available', reason_code: 'sftp_ready' },
        { id: 'persistence', status: 'available', reason_code: 'tmux_ready' },
        { id: 'agent_detect', status: 'available', reason_code: 'agents_ready' },
        { id: 'convo_read', status: 'available', reason_code: 'convo_ready' },
        { id: 'live_updates', status: 'not_enabled', reason_code: 'corrald_not_installed' },
      ],
    },
  }
  const step3Tmux = onboarding.computeOnboardingChecklist({
    hosts: [tmuxHost],
    sessions: [],
    pushEnabled: false,
    dismissed: false,
  })
  assert.equal(step3Tmux.currentStepId, 'open_session')
  assert.equal(step3Tmux.completedCoreCount, 2)
  assert.equal(step3Tmux.nextAction.kind, 'open_session')
  assert.equal(step3Tmux.nextAction.sessionKind, 'tmux')

  // Persistent session open, no agents yet -> Step 4 (start_agent).
  const step4 = onboarding.computeOnboardingChecklist({
    hosts: [tmuxHost],
    sessions: [{ id: 's1', host_id: 3, persistence: 'tmux', state: 'running', meta: { t: 'tmux', workspaces: [] } }],
    pushEnabled: false,
    dismissed: false,
  })
  assert.equal(step4.currentStepId, 'start_agent')
  assert.equal(step4.completedCoreCount, 3)
  assert.equal(step4.nextAction.kind, 'start_agent')

  // Active agent running, push still off -> coreDone=true (optional step 5 does NOT block completion), auto-hides unless reopened.
  const allCoreDone = onboarding.computeOnboardingChecklist({
    hosts: [tmuxHost],
    sessions: [
      {
        id: 's1',
        host_id: 3,
        persistence: 'tmux',
        state: 'running',
        meta: { t: 'tmux', workspaces: [{ agents: [{ pane_id: '%1', agent: 'claude' }] }] },
      },
    ],
    pushEnabled: false,
    dismissed: false,
  })
  assert.equal(allCoreDone.coreDone, true)
  assert.equal(allCoreDone.completedCoreCount, 4)
  assert.equal(allCoreDone.visible, false)
  assert.equal(allCoreDone.steps[4].state, 'pending')
  assert.equal(allCoreDone.nextAction.kind, 'enable_push')

  const reopenedDone = onboarding.computeOnboardingChecklist({
    hosts: [tmuxHost],
    sessions: [
      {
        id: 's1',
        host_id: 3,
        persistence: 'tmux',
        state: 'running',
        meta: { t: 'tmux', workspaces: [{ agents: [{ pane_id: '%1', agent: 'claude' }] }] },
      },
    ],
    pushEnabled: true,
    dismissed: true,
    forceShow: true,
  })
  assert.equal(reopenedDone.visible, true)
  assert.equal(reopenedDone.steps[4].state, 'done')

  // Active herdr/tmux session (or even running agent) must NOT mark readiness done
  // when no host has passed readiness check (unchecked or missing agent CLI / mux).
  const uncheckedWithHerdrSession = onboarding.computeOnboardingChecklist({
    hosts: [uncheckedHost],
    sessions: [{ id: 's-herdr', host_id: 1, persistence: 'herdr', state: 'running', meta: { t: 'herdr', workspaces: [] } }],
    pushEnabled: false,
    dismissed: false,
  })
  assert.equal(uncheckedWithHerdrSession.currentStepId, 'readiness')
  assert.equal(uncheckedWithHerdrSession.steps[1].state, 'current')
  assert.equal(uncheckedWithHerdrSession.steps[2].state, 'done')
  assert.equal(uncheckedWithHerdrSession.coreDone, false)
  assert.equal(uncheckedWithHerdrSession.nextAction.kind, 'open_readiness')
  assert.equal(uncheckedWithHerdrSession.nextAction.hostId, 1)

  const uncheckedWithAgentSession = onboarding.computeOnboardingChecklist({
    hosts: [uncheckedHost],
    sessions: [
      {
        id: 's-tmux',
        host_id: 1,
        persistence: 'tmux',
        state: 'running',
        meta: { t: 'tmux', workspaces: [{ agents: [{ pane_id: '%1', agent: 'claude' }] }] },
      },
    ],
    pushEnabled: false,
    dismissed: false,
  })
  assert.equal(uncheckedWithAgentSession.currentStepId, 'readiness')
  assert.equal(uncheckedWithAgentSession.steps[1].state, 'current')
  assert.equal(uncheckedWithAgentSession.coreDone, false)
  assert.equal(uncheckedWithAgentSession.nextAction.kind, 'open_readiness')

  const noCliWithSession = onboarding.computeOnboardingChecklist({
    hosts: [
      {
        id: 12,
        name: 'no-cli-box',
        auth: 'key',
        capabilities: { os: 'linux', herdr: 'installed', herdr_version: '0.9.5', checked_at: 1700000000 },
        diagnostics: {
          corrald_state: 'not_installed',
          items: [],
          readiness: [
            { id: 'terminal', status: 'available', reason_code: 'terminal_ready' },
            { id: 'files', status: 'available', reason_code: 'sftp_ready' },
            { id: 'persistence', status: 'available', reason_code: 'herdr_ready' },
            { id: 'agent_detect', status: 'unavailable', reason_code: 'agents_none_installed' },
            { id: 'convo_read', status: 'available', reason_code: 'convo_ready' },
            { id: 'live_updates', status: 'not_enabled', reason_code: 'corrald_not_installed' },
          ],
        },
      },
    ],
    sessions: [{ id: 's-herdr-2', host_id: 12, persistence: 'herdr', state: 'running', meta: { t: 'herdr', workspaces: [] } }],
    pushEnabled: false,
    dismissed: false,
  })
  assert.equal(noCliWithSession.currentStepId, 'readiness')
  assert.equal(noCliWithSession.steps[1].state, 'current')
  assert.equal(noCliWithSession.coreDone, false)
  assert.equal(noCliWithSession.nextAction.kind, 'open_readiness')
  assert.equal(noCliWithSession.nextAction.answerKind, 'no_agent_cli')

  // Multiple hosts: if at least one host has ready/partial readiness result, readiness step is done.
  const mixedHosts = onboarding.computeOnboardingChecklist({
    hosts: [uncheckedHost, tmuxHost],
    sessions: [],
    pushEnabled: false,
    dismissed: false,
  })
  assert.equal(mixedHosts.steps[1].state, 'done')
  assert.equal(mixedHosts.currentStepId, 'open_session')

  // Prefs not yet synced from server -> checklist stays hidden so dismissed users never see a flash on login.
  const beforePrefsSyncEmpty = onboarding.computeOnboardingChecklist({
    hosts: [],
    sessions: [],
    pushEnabled: false,
    dismissed: false,
    prefsReady: false,
  })
  assert.equal(beforePrefsSyncEmpty.visible, false)

  const beforePrefsSyncHost = onboarding.computeOnboardingChecklist({
    hosts: [uncheckedHost],
    sessions: [],
    pushEnabled: false,
    dismissed: false,
    prefsReady: false,
  })
  assert.equal(beforePrefsSyncHost.visible, false)

  // Once server prefs finish loading: dismissed stays hidden, non-dismissed becomes visible.
  const afterPrefsSyncDismissed = onboarding.computeOnboardingChecklist({
    hosts: [uncheckedHost],
    sessions: [],
    pushEnabled: false,
    dismissed: true,
    prefsReady: true,
  })
  assert.equal(afterPrefsSyncDismissed.visible, false)

  const afterPrefsSyncActive = onboarding.computeOnboardingChecklist({
    hosts: [uncheckedHost],
    sessions: [],
    pushEnabled: false,
    dismissed: false,
    prefsReady: true,
  })
  assert.equal(afterPrefsSyncActive.visible, true)

  // Manual reopen (forceShow) still opens checklist even if prefs sync has not completed.
  const forceBeforePrefsSync = onboarding.computeOnboardingChecklist({
    hosts: [uncheckedHost],
    sessions: [],
    pushEnabled: false,
    dismissed: true,
    prefsReady: false,
    forceShow: true,
  })
  assert.equal(forceBeforePrefsSync.visible, true)

  // Push completion: when gateway disables Web Push (enabled=false), only configured webhook counts.
  assert.equal(
    onboarding.isOnboardingPushDone('on', { enabled: false, devices: [{ id: 1 }], webhook_configured: false }),
    false,
  )
  assert.equal(
    onboarding.isOnboardingPushDone('off', { enabled: false, devices: [], webhook_configured: true }),
    true,
  )
  assert.equal(
    onboarding.isOnboardingPushDone('on', { enabled: true, devices: [], webhook_configured: false }),
    true,
  )
  assert.equal(
    onboarding.isOnboardingPushDone('off', { enabled: true, devices: [{ id: 1 }], webhook_configured: false }),
    true,
  )
  assert.equal(
    onboarding.isOnboardingPushDone('off', { enabled: true, devices: [], webhook_configured: false }),
    false,
  )
  assert.equal(onboarding.isOnboardingPushDone('on', null), false)
}

// ----------------------------------------------------------------------------
// 2. Host agent readiness direct answer (evaluateHostAgentAnswer)
// ----------------------------------------------------------------------------
{
  const macHost = {
    id: 10,
    name: 'mac',
    auth: 'key',
    capabilities: { os: 'darwin', tmux: 'installed', herdr: 'missing', checked_at: 1700000000 },
    diagnostics: {
      corrald_state: 'unsupported',
      items: [],
      readiness: [
        { id: 'terminal', status: 'available', reason_code: 'terminal_ready' },
        { id: 'files', status: 'available', reason_code: 'sftp_ready' },
        { id: 'persistence', status: 'available', reason_code: 'tmux_ready' },
        { id: 'agent_detect', status: 'unavailable', reason_code: 'non_linux', params: { os: 'macOS' } },
        { id: 'convo_read', status: 'unavailable', reason_code: 'non_linux', params: { os: 'macOS' } },
        { id: 'live_updates', status: 'not_enabled', reason_code: 'corrald_unsupported_platform' },
      ],
    },
  }
  assert.equal(onboarding.evaluateHostAgentAnswer(macHost).kind, 'unsupported')

  const noCliHost = {
    id: 11,
    name: 'linux-empty',
    auth: 'key',
    capabilities: { os: 'linux', tmux: 'installed', herdr: 'installed', herdr_version: '0.9.5', checked_at: 1700000000 },
    diagnostics: {
      corrald_state: 'not_installed',
      items: [],
      readiness: [
        { id: 'terminal', status: 'available', reason_code: 'terminal_ready' },
        { id: 'files', status: 'available', reason_code: 'sftp_ready' },
        { id: 'persistence', status: 'available', reason_code: 'herdr_ready' },
        { id: 'agent_detect', status: 'unavailable', reason_code: 'agents_none_installed' },
        { id: 'convo_read', status: 'available', reason_code: 'convo_ready' },
        { id: 'live_updates', status: 'not_enabled', reason_code: 'corrald_not_installed' },
      ],
    },
  }
  assert.equal(onboarding.evaluateHostAgentAnswer(noCliHost).kind, 'no_agent_cli')
}

// ----------------------------------------------------------------------------
// 3. D04: Zero-host Agents empty state & Hosts empty state copy
// ----------------------------------------------------------------------------
{
  const zeroPlan = onboarding.resolveAgentsEmptyPlan({ hosts: [], sessions: [] })
  assert.equal(zeroPlan.step, 'add_host')
  assert.equal(zeroPlan.messageKey, 'agents.noHosts')

  // tmux-ready host gets open_tmux without forcing herdr install.
  const tmuxOnlyPlan = onboarding.resolveAgentsEmptyPlan({
    hosts: [
      {
        id: 7,
        name: 'prod-tmux',
        auth: 'key',
        capabilities: { os: 'linux', tmux: 'installed', tmux_version: '3.3', herdr: 'missing', proc_stat: 'readable', checked_at: 1700000000 },
        diagnostics: {
          corrald_state: 'not_installed',
          items: [],
          readiness: [
            { id: 'persistence', status: 'available', reason_code: 'tmux_ready' },
            { id: 'agent_detect', status: 'available', reason_code: 'agents_ready' },
          ],
        },
      },
    ],
    sessions: [],
  })
  assert.equal(tmuxOnlyPlan.step, 'open_tmux')
  assert.equal(tmuxOnlyPlan.hostId, 7)

  // Hosts empty copy mentions coding agents & phone/browser in both languages, using host terminology consistently.
  i18n.setLang('zh-CN')
  assert.match(i18n.t('hosts.empty.short'), /智能体/)
  assert.match(i18n.t('hosts.empty.short'), /手机/)
  assert.match(i18n.t('agents.noHosts'), /第一台主机/)
  assert.ok(!i18n.t('agents.noHosts').includes('服务器'))
  assert.ok(!i18n.t('terms.noneNoHosts').includes('服务器'))
  assert.ok(!i18n.t('agents.noHosts').includes('tmux 或 herdr'))

  i18n.setLang('en')
  assert.match(i18n.t('hosts.empty.short'), /coding agents/i)
  assert.match(i18n.t('hosts.empty.short'), /phone/i)
  assert.match(i18n.t('agents.noHosts'), /first host/i)
  assert.ok(!/server/i.test(i18n.t('agents.noHosts')))
  assert.ok(!/server/i.test(i18n.t('terms.noneNoHosts')))
}

// ----------------------------------------------------------------------------
// 4. D07: Terminal empty state & NewTabDialog zero-host primary action
// ----------------------------------------------------------------------------
{
  const termTabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
  assert.match(termTabsSrc, /hasHosts === false \? t\('terms\.noneNoHosts'\) : t\('terms\.none'\)/)
  assert.match(termTabsSrc, /navigate\('\/hosts\/new'\)/)
  assert.match(termTabsSrc, /t\('hosts\.addFirst'\)/)

  const newDlgSrc = readSrc('../src/terminal/NewSessionDialog.tsx')
  assert.match(newDlgSrc, /hosts !== null && hosts\.length === 0/)
  assert.match(newDlgSrc, /navigate\('\/hosts\/new'\)/)
  assert.match(newDlgSrc, /t\('hosts\.addFirst'\)/)
}

// ----------------------------------------------------------------------------
// 5. D16: OpenPicker option ordering, recommendation badge, and goal copy
// ----------------------------------------------------------------------------
{
  // Both herdr & tmux -> herdr first and recommended; tmux not marked recommended.
  assert.deepEqual(openPicker.resolvePickerNewOptions({ herdr: true, tmux: true }), [
    { kind: 'herdr_new', recommendedForAgents: true },
    { kind: 'tmux_new', recommendedForAgents: false },
    { kind: 'shell', recommendedForAgents: false },
  ])

  // tmux only -> tmux recommended for agents (does not push herdr).
  assert.deepEqual(openPicker.resolvePickerNewOptions({ herdr: false, tmux: true }), [
    { kind: 'tmux_new', recommendedForAgents: true },
    { kind: 'shell', recommendedForAgents: false },
  ])

  // unknown probe -> tmux + shell, neither recommended without confirmation.
  assert.deepEqual(openPicker.resolvePickerNewOptions({ herdr: false, tmux: false, unknown: true }), [
    { kind: 'tmux_new', recommendedForAgents: false },
    { kind: 'shell', recommendedForAgents: false },
  ])

  // shell only -> just shell.
  assert.deepEqual(openPicker.resolvePickerNewOptions({ herdr: false, tmux: false }), [
    { kind: 'shell', recommendedForAgents: false },
  ])

  i18n.setLang('zh-CN')
  assert.match(i18n.t('picker.herdrNewHint'), /多标签.*继续运行/)
  assert.match(i18n.t('picker.tmuxNewHint'), /关闭浏览器后继续运行/)
  assert.match(i18n.t('picker.shellHint'), /断线.*不显示在智能体页/)
  i18n.setLang('en')
  assert.match(i18n.t('picker.herdrNewHint'), /tabs.*split.*close/i)
  assert.match(i18n.t('picker.tmuxNewHint'), /keeps running.*close/i)
  assert.match(i18n.t('picker.shellHint'), /disconnect.*agents/i)
}

// ----------------------------------------------------------------------------
// 6. D17: Live tmux vs herdr session name rules in OpenPicker
// ----------------------------------------------------------------------------
{
  // herdr-only: invalid chars flagged immediately.
  const hOnlyEmpty = renamePolicy.evaluateNewSessionName('', { hasTmux: false, hasHerdr: true })
  assert.equal(hOnlyEmpty.ruleHintKey, 'picker.nameRule.herdrOnly')
  const hOnlyDot = renamePolicy.evaluateNewSessionName('my.app', { hasTmux: false, hasHerdr: true })
  assert.equal(hOnlyDot.herdrError, 'invalid_chars')
  assert.equal(hOnlyDot.tmuxOnlyCompatible, false)

  // tmux-only: dot/colon shows preview; '#' and trailing ';' flagged immediately.
  const tOnlyEmpty = renamePolicy.evaluateNewSessionName('', { hasTmux: true, hasHerdr: false })
  assert.equal(tOnlyEmpty.ruleHintKey, 'picker.nameRule.tmuxOnly')
  const tOnlyDot = renamePolicy.evaluateNewSessionName('my.app:1', { hasTmux: true, hasHerdr: false })
  assert.equal(tOnlyDot.tmuxError, '')
  assert.equal(tOnlyDot.tmuxPreview, 'my_app_1')
  const tOnlyHash = renamePolicy.evaluateNewSessionName('bad#name', { hasTmux: true, hasHerdr: false })
  assert.equal(tOnlyHash.tmuxError, 'has_hash')
  assert.equal(tOnlyHash.tmuxPreview, null)

  // Both tmux & herdr: focus switches static hint; dot/space triggers tmuxOnlyCompatible notice.
  assert.equal(
    renamePolicy.evaluateNewSessionName('', { hasTmux: true, hasHerdr: true }).ruleHintKey,
    'picker.nameRule.both',
  )
  assert.equal(
    renamePolicy.evaluateNewSessionName('', { hasTmux: true, hasHerdr: true, focusKind: 'herdr_new' }).ruleHintKey,
    'picker.nameRule.herdrOnly',
  )
  assert.equal(
    renamePolicy.evaluateNewSessionName('', { hasTmux: true, hasHerdr: true, focusKind: 'tmux_new' }).ruleHintKey,
    'picker.nameRule.tmuxOnly',
  )

  const bothDot = renamePolicy.evaluateNewSessionName('proj.v1', { hasTmux: true, hasHerdr: true })
  assert.equal(bothDot.tmuxOnlyCompatible, true)
  assert.equal(bothDot.tmuxPreview, 'proj_v1')
  assert.equal(bothDot.herdrError, 'invalid_chars')

  const bothSpace = renamePolicy.evaluateNewSessionName('my session', { hasTmux: true, hasHerdr: true })
  assert.equal(bothSpace.tmuxOnlyCompatible, true)
  assert.equal(bothSpace.tmuxPreview, null)

  const bothSafe = renamePolicy.evaluateNewSessionName('proj_v1-a', { hasTmux: true, hasHerdr: true })
  assert.equal(bothSafe.tmuxOnlyCompatible, false)
  assert.equal(bothSafe.herdrError, '')
  assert.equal(bothSafe.tmuxError, '')
}

// ----------------------------------------------------------------------------
// 7. D34: Host menu "Browse files" entry & session picker + Terminal ?files=1
// ----------------------------------------------------------------------------
{
  // Prefers running over reconnecting session on same host.
  const picked = hostsLogic.pickSessionForHostFiles(5, [
    { id: 's-other', host_id: 2, state: 'running' },
    { id: 's-reconn', host_id: 5, state: 'reconnecting' },
    { id: 's-live', host_id: 5, state: 'running' },
  ])
  assert.equal(picked?.id, 's-live')

  const fallbackReconn = hostsLogic.pickSessionForHostFiles(5, [
    { id: 's-reconn', host_id: 5, state: 'reconnecting' },
  ])
  assert.equal(fallbackReconn?.id, 's-reconn')

  assert.equal(hostsLogic.pickSessionForHostFiles(9, [{ id: 's-live', host_id: 5, state: 'running' }]), null)

  const hostsSrc = readSrc('../src/pages/Hosts.tsx')
  assert.match(hostsSrc, /t\('hosts\.browseFiles'\)/)
  assert.match(hostsSrc, /t\('hosts\.readinessCheck'\)/)
  assert.match(hostsSrc, /pickSessionForHostFiles/)
  assert.match(hostsSrc, /\?files=1/)
  assert.match(hostsSrc, /GettingStartedCard/)
  assert.match(hostsSrc, /t\('hosts\.helpMenu'\)/)
  // Review fixes: push check uses isOnboardingPushDone, skips GET /api/push when checklist is hidden,
  // and checklist waits for server prefs sync via usePrefsConfirmed().
  assert.match(hostsSrc, /usePrefsConfirmed/)
  assert.match(hostsSrc, /prefsReady:\s*prefsSynced/)
  assert.match(hostsSrc, /isOnboardingPushDone/)
  assert.match(hostsSrc, /if \(!onboardingModel\.visible\) return[\s\S]*?'\/api\/push'/)
  assert.match(hostsSrc, /\[onboardingModel\.visible\]/)

  const termSrc = readSrc('../src/pages/Terminal.tsx')
  assert.match(termSrc, /q\.get\('files'\) !== '1'/)
  assert.match(termSrc, /q\.delete\('files'\)/)
}

// ----------------------------------------------------------------------------
// 8. Reopen checklist from Settings -> About & HostDiagnostics readiness view
// ----------------------------------------------------------------------------
{
  const settingsSrc = readSrc('../src/pages/Settings.tsx')
  assert.match(settingsSrc, /data-setting-item="onboardingGuide"/)
  assert.match(settingsSrc, /onboardingDismissed:\s*false/)
  assert.match(settingsSrc, /navigate\('\/hosts\?guide=1'\)/)

  const settingsNavSrc = readSrc('../src/pages/settingsNav.ts')
  assert.match(settingsNavSrc, /id:\s*'onboardingGuide'/)

  const diagSrc = readSrc('../src/pages/HostDiagnostics.tsx')
  assert.match(diagSrc, /t\('readiness\.sectionTitle'\)/)
  assert.match(diagSrc, /t\('readiness\.question'\)/)
  assert.match(diagSrc, /diagnostics\.readiness/)
  assert.match(diagSrc, /<details className="host-caps-group host-diag-details">/)
  assert.match(diagSrc, /t\('hostDiag\.detailsTitle'/)
  assert.match(diagSrc, /t\('hostDiag\.detailsUnavailable'/)

  // Readiness verdict card uses declarative label in zh & en.
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('readiness.question'), '智能体可用性')
  assert.equal(i18n.t('onboarding.step.add_host.title'), '添加主机')
  assert.equal(i18n.t('onboarding.step.start_agent.title'), '启动智能体')
  assert.equal(i18n.t('onboarding.optPush.note'), '可选：开启推送，第一次「等你处理」时提醒你')
  assert.equal(i18n.t('hostDiag.detailsTitle', { count: 9 }), '详细检查项（9）')
  assert.equal(i18n.t('hostDiag.detailsUnavailable', { count: 2 }), '2 项不可用')

  i18n.setLang('en')
  assert.equal(i18n.t('readiness.question'), 'Agent readiness')
  assert.equal(i18n.t('onboarding.step.add_host.title'), 'Add a host')
  assert.equal(i18n.t('onboarding.step.readiness.title'), 'Readiness check')
  assert.equal(i18n.t('onboarding.step.open_session.title'), 'Open session')
  assert.equal(i18n.t('onboarding.step.start_agent.title'), 'Start an agent')
  assert.match(i18n.t('onboarding.optPush.note'), /^Optional:/i)
  assert.equal(i18n.t('hostDiag.detailsTitle', { count: 9 }), 'Detailed checks (9)')
  assert.equal(i18n.t('hostDiag.detailsUnavailable', { count: 2 }), '2 unavailable')

  // GettingStartedCard renders only the 4 core steps in the grid and puts optional push in a compact footer row.
  const cardSrc = readSrc('../src/components/GettingStartedCard.tsx')
  assert.match(cardSrc, /model\.steps\.filter\(\(s\) => !s\.optional\)/)
  assert.match(cardSrc, /className=\{'onboarding-opt-row'/)
  assert.match(cardSrc, /t\('onboarding\.optPush\.note'\)/)

  // CSS enforces 4 -> 2 -> 1 columns and single-line step titles.
  const appCss = readSrc('../src/styles/app.css')
  assert.match(appCss, /\.onboarding-steps\s*\{[^}]*grid-template-columns:\s*repeat\(4,\s*minmax\(0,\s*1fr\)\)/)
  assert.match(appCss, /\.onboarding-step-title\s*\{[^}]*white-space:\s*nowrap/)
  assert.match(appCss, /@media \(max-width: 799\.98px\)\s*\{\s*\.onboarding-steps\s*\{\s*grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\)/)
  assert.match(appCss, /\.host-diag-details-summary/)

  const agentsSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(agentsSrc, /resolveAgentsEmptyPlan/)
  assert.match(agentsSrc, /t\('hosts\.addFirst'\)/)
  assert.match(agentsSrc, /t\('agents\.openTmux'\)/)
}

// ----------------------------------------------------------------------------
// 9. Prefs server-sync confirmation (prevents checklist flash on login)
// ----------------------------------------------------------------------------
{
  const rawPrefsSrc = readSrc('../src/prefs.ts')
  let resolveSettings = null
  let subNotifies = 0
  let activeUnsub = null
  globalThis.__ux12PrefsDeps = {
    useSyncExternalStore(subscribe, getSnapshot) {
      if (!activeUnsub) activeUnsub = subscribe(() => subNotifies++)
      return getSnapshot()
    },
    api(method, path) {
      if (method === 'GET' && path === '/api/me/settings') {
        return new Promise((resolve) => {
          resolveSettings = resolve
        })
      }
      return Promise.resolve({})
    },
    authGen: () => 1,
    unauthorized: () => {},
    reloadPage: () => {},
    resolveScheme: () => ({ dark: false }),
    controlChars: /[\x00-\x1f]/,
    sanitizeLayout: () => null,
  }
  globalThis.window = {
    location: { origin: 'https://corral.example' },
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    addEventListener() {},
    setTimeout: (fn) => setTimeout(fn, 0),
    clearTimeout: (id) => clearTimeout(id),
  }
  globalThis.document = {
    documentElement: {
      lang: 'zh-CN',
      style: { setProperty() {} },
      classList: { add() {}, remove() {} },
      setAttribute() {},
      removeAttribute() {},
    },
    visibilityState: 'visible',
    addEventListener() {},
    querySelectorAll: () => [],
  }
  const strippedPrefs = rawPrefsSrc
    .replace(/^import .* from 'react'\r?\n/m, 'const { useSyncExternalStore } = globalThis.__ux12PrefsDeps;\n')
    .replace(/^import .* from '\.\/api'\r?\n/m, 'const { api, authGen, unauthorized } = globalThis.__ux12PrefsDeps;\n')
    .replace(/^import .* from '\.\/leaveGuard'\r?\n/m, 'const { reloadPage } = globalThis.__ux12PrefsDeps;\n')
    .replace(/^import .* from '\.\/terminal\/themes'\r?\n/m, 'const { resolveScheme } = globalThis.__ux12PrefsDeps;\n')
    .replace(/^import .* from '\.\/terminal\/macro'\r?\n/m, 'const { controlChars } = globalThis.__ux12PrefsDeps;\n')
    .replace(/^import .* from '\.\/terminal\/layout'\r?\n/m, 'const { sanitizeLayout } = globalThis.__ux12PrefsDeps;\n')
  const { outputText: prefsJs } = ts.transpileModule(strippedPrefs, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  const prefsMod = await import(`data:text/javascript;base64,${Buffer.from(prefsJs).toString('base64')}`)

  // Before server sync finishes: prefsConfirmed / usePrefsConfirmed is false.
  assert.equal(prefsMod.prefsConfirmed(), false)
  assert.equal(prefsMod.usePrefsConfirmed(), false)

  const syncPromise = prefsMod.syncPrefsFromServer(42)
  // Still pending network response -> still false; checklist must stay hidden.
  assert.equal(prefsMod.prefsConfirmed(), false)
  assert.equal(prefsMod.usePrefsConfirmed(), false)
  const midLoginModel = onboarding.computeOnboardingChecklist({
    hosts: [],
    sessions: [],
    pushEnabled: false,
    dismissed: prefsMod.getPrefs().onboardingDismissed,
    prefsReady: prefsMod.usePrefsConfirmed(),
  })
  assert.equal(midLoginModel.visible, false)

  const notifiesBefore = subNotifies
  resolveSettings({ onboardingDismissed: true })
  await syncPromise

  assert.equal(prefsMod.prefsConfirmed(), true)
  assert.equal(prefsMod.usePrefsConfirmed(), true)
  assert.equal(prefsMod.getPrefs().onboardingDismissed, true)
  assert.ok(subNotifies > notifiesBefore, 'completing server prefs sync must notify subscribers')

  const afterLoginModel = onboarding.computeOnboardingChecklist({
    hosts: [],
    sessions: [],
    pushEnabled: false,
    dismissed: prefsMod.getPrefs().onboardingDismissed,
    prefsReady: prefsMod.usePrefsConfirmed(),
  })
  assert.equal(afterLoginModel.visible, false)

  // Sign-out resets confirmation so next sign-in waits for server prefs again.
  prefsMod.resetPrefsSession()
  assert.equal(prefsMod.prefsConfirmed(), false)
  assert.equal(prefsMod.usePrefsConfirmed(), false)
  activeUnsub?.()
  delete globalThis.__ux12PrefsDeps
}

console.log('ux12-guide (onboarding + D04/D07/D16/D17/D34): all tests passed')
