import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

function loadTs(rel, transforms = []) {
  let src = readSrc(rel)
  for (const [from, to] of transforms) src = src.replaceAll(from, to)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const routePolicy = await import(loadTs('../src/routePolicy.ts'))
const draftPolicy = await import(loadTs('../src/terminal/draftTabPolicy.ts'))
const onboarding = await import(loadTs('../src/terminal/onboardingLogic.ts'))

// ============================================================================
// 1. routePolicy: default '/' workbench switch, '/hosts', '/keys' under Hosts
// ============================================================================
{
  assert.equal(routePolicy.resolveRootTarget(undefined), 'agents')
  assert.equal(routePolicy.resolveRootTarget('agents'), 'agents')
  assert.equal(routePolicy.resolveRootTarget('hosts'), 'hosts')

  // Primary nav hrefs adapt cleanly to defaultHome
  assert.equal(routePolicy.primaryNavHref('agents', 'agents'), '/')
  assert.equal(routePolicy.primaryNavHref('agents', 'hosts'), '/agents')
  assert.equal(routePolicy.primaryNavHref('terminals', 'agents'), '/t')
  assert.equal(routePolicy.primaryNavHref('hosts', 'agents'), '/hosts')
  assert.equal(routePolicy.primaryNavHref('hosts', 'hosts'), '/hosts')

  // Active nav calculation
  assert.equal(routePolicy.activeNavForPath('/', 'agents'), 'agents')
  assert.equal(routePolicy.activeNavForPath('/', 'hosts'), 'hosts')
  assert.equal(routePolicy.activeNavForPath('/agents', 'hosts'), 'agents')
  assert.equal(routePolicy.activeNavForPath('/hosts', 'agents'), 'hosts')
  assert.equal(routePolicy.activeNavForPath('/keys', 'agents'), 'hosts', '/keys highlights hosts nav')
  assert.equal(routePolicy.activeNavForPath('/t/s123', 'agents'), 'terminals')

  // Path classification
  assert.equal(routePolicy.isAgentsWorkbenchPath('/', 'agents'), true)
  assert.equal(routePolicy.isAgentsWorkbenchPath('/', 'hosts'), false)
  assert.equal(routePolicy.isAgentsWorkbenchPath('/agents', 'hosts'), true)
  assert.equal(routePolicy.isHostsListPath('/', 'agents'), false)
  assert.equal(routePolicy.isHostsListPath('/', 'hosts'), true)
  assert.equal(routePolicy.isHostsListPath('/hosts', 'agents'), true)

  // Rail primary order: agents -> terminals -> hosts (-> recordings), NO 'keys'
  const nav = routePolicy.workbenchPrimaryNavItems({ defaultHome: 'agents', showTerminals: true, showRecordings: true })
  assert.deepEqual(
    nav.map((x) => x.key),
    ['agents', 'terminals', 'hosts', 'recordings'],
  )
  assert.equal(nav.some((x) => x.key === 'keys'), false)

  // HostEdit return path
  assert.equal(routePolicy.resolveHostEditReturnPath('?from=workbench', 'agents', { saved: true }), '/')
  assert.equal(routePolicy.resolveHostEditReturnPath('?from=workbench', 'hosts', { saved: true }), '/agents')
  assert.equal(routePolicy.resolveHostEditReturnPath('', 'agents', { saved: true }), '/hosts')
  assert.equal(routePolicy.resolveHostEditReturnPath('', 'agents', { saved: false }), '/hosts')
}

// ============================================================================
// 2. draftTabPolicy: CLI capabilities, high-risk auto-approve reset guard,
//    fresh "+" draft isolation, running-history dedup, honest launch copy
// ============================================================================
{
  assert.equal(draftPolicy.isDraftTabKey(draftPolicy.makeDraftTabKey('abc')), true)
  assert.equal(draftPolicy.isDraftTabKey('host:1:pane:%1'), false)
  assert.equal(draftPolicy.isLaunchableAgentKind('claude'), true)
  assert.equal(draftPolicy.isLaunchableAgentKind('devin'), true)
  assert.equal(draftPolicy.isLaunchableAgentKind('pi'), false, 'pi is excluded from new launch')

  // Devin supports --model, tool-default effort, direct_send first message
  const devinCaps = draftPolicy.getCliDraftCapabilities('devin')
  assert.equal(devinCaps.supportsModel, true)
  assert.equal(devinCaps.effortDisplay, 'tool_default')
  assert.equal(devinCaps.firstMessageDelivery, 'direct_send')

  const claudeCaps = draftPolicy.getCliDraftCapabilities('claude')
  assert.equal(claudeCaps.supportsModel, true)
  assert.equal(claudeCaps.effortDisplay, 'selectable')
  assert.equal(claudeCaps.firstMessageDelivery, 'composer_draft')

  // High-risk mode detection
  for (const hr of ['auto', 'yolo', 'bypassPermissions', 'full-auto', 'dangerous']) {
    assert.equal(draftPolicy.isHighRiskPermissionMode(hr), true, `${hr} must be flagged high-risk`)
  }
  assert.equal(draftPolicy.isHighRiskPermissionMode('default'), false)
  assert.equal(draftPolicy.isHighRiskPermissionMode('plan'), false)

  // Mandatory High-Risk Auto-Approve Reset Guard on every context change:
  const baseCtx = { hostId: 1, dir: '/home/dev/app', worktree: false, kind: 'claude', permissionMode: 'auto' }

  // (a) Host change resets auto-approve -> default
  const rHost = draftPolicy.resetHighRiskPermissionOnContextChange(baseCtx, {
    hostId: 2,
    dir: '/home/dev/app',
    worktree: false,
    kind: 'claude',
  })
  assert.equal(rHost.permissionMode, 'default')
  assert.equal(rHost.didResetHighRisk, true)
  assert.deepEqual(rHost.changedDimensions, ['host'])

  // (b) Directory change resets auto-approve -> default
  const rDir = draftPolicy.resetHighRiskPermissionOnContextChange(baseCtx, {
    hostId: 1,
    dir: '/home/dev/other',
    worktree: false,
    kind: 'claude',
  })
  assert.equal(rDir.permissionMode, 'default')
  assert.equal(rDir.didResetHighRisk, true)
  assert.deepEqual(rDir.changedDimensions, ['dir'])

  // (c) Worktree toggle resets auto-approve -> default
  const rWt = draftPolicy.resetHighRiskPermissionOnContextChange(baseCtx, {
    hostId: 1,
    dir: '/home/dev/app',
    worktree: true,
    kind: 'claude',
  })
  assert.equal(rWt.permissionMode, 'default')
  assert.equal(rWt.didResetHighRisk, true)
  assert.deepEqual(rWt.changedDimensions, ['worktree'])

  // (d) Tool change resets auto-approve -> default
  const rKind = draftPolicy.resetHighRiskPermissionOnContextChange(baseCtx, {
    hostId: 1,
    dir: '/home/dev/app',
    worktree: false,
    kind: 'codex',
  })
  assert.equal(rKind.permissionMode, 'default')
  assert.equal(rKind.didResetHighRisk, true)
  assert.deepEqual(rKind.changedDimensions, ['kind'])

  // (e) Fresh "+" draft NEVER inherits high-risk auto-approve
  const fresh = draftPolicy.createFreshDraftState({ kind: 'claude', permissionMode: 'auto' })
  assert.equal(fresh.permissionMode, 'default')
  assert.equal(fresh.worktree, false)

  // (f) Non-high-risk mode preserved when supported by target tool
  const rSafe = draftPolicy.resetHighRiskPermissionOnContextChange(
    { hostId: 1, dir: '/home/dev/app', worktree: false, kind: 'claude', permissionMode: 'plan' },
    { hostId: 2, dir: '/home/dev/app', worktree: false, kind: 'claude' },
  )
  assert.equal(rSafe.permissionMode, 'plan')
  assert.equal(rSafe.didResetHighRisk, false)

  // Honest launch button copy
  assert.equal(
    draftPolicy.resolveLaunchButtonCopyKey({ kind: 'claude', hasFirstMessage: false, tabMode: 'new' }),
    'newAgent.start',
  )
  assert.equal(
    draftPolicy.resolveLaunchButtonCopyKey({ kind: 'claude', hasFirstMessage: true, tabMode: 'new' }),
    'newAgent.startWithDraft',
  )
  assert.equal(
    draftPolicy.resolveLaunchButtonCopyKey({ kind: 'codex', hasFirstMessage: true, tabMode: 'new' }),
    'newAgent.startWithDraft',
  )
  assert.equal(
    draftPolicy.resolveLaunchButtonCopyKey({ kind: 'devin', hasFirstMessage: true, tabMode: 'new' }),
    'newAgent.startAndSend',
  )
  assert.equal(
    draftPolicy.resolveLaunchButtonCopyKey({ kind: 'claude', hasFirstMessage: false, tabMode: 'resume', isRunningHistory: true }),
    'newAgent.openRunning',
  )

  // Running history dedup switches directly instead of spawning duplicate
  const runningSess = { id: 'sess-live-1' }
  const actLive = draftPolicy.resolveHistorySelectAction(
    { id: 'h-1', kind: 'claude', dir: '/repo', hostId: 1 },
    { match: 'exact', s: runningSess, pane: '%4' },
  )
  assert.equal(actLive.action, 'switch_live')
  assert.equal(actLive.pane, '%4')

  const actFork = draftPolicy.resolveHistorySelectAction(
    { id: 'h-1', kind: 'claude', dir: '/repo', hostId: 1 },
    { match: 'exact', s: runningSess, pane: '%4' },
    { wantFork: true },
  )
  assert.equal(actFork.action, 'resume_bound')

  // Host & dir history filter
  const histItems = [
    { id: '1', hostId: 1, dir: '/repo/a' },
    { id: '2', hostId: 2, dir: '/repo/a' },
    { id: '3', hostId: 1, dir: '/repo/b' },
  ]
  assert.deepEqual(
    draftPolicy.filterHistoryByHostAndDir(histItems, { hostScope: 'current', currentHostId: 1, dirFilter: '/repo/a' }).map((x) => x.id),
    ['1'],
  )
  assert.deepEqual(
    draftPolicy.filterHistoryByHostAndDir(histItems, { hostScope: 'all', currentHostId: 1, dirFilter: '/repo/a' }).map((x) => x.id),
    ['1', '2'],
  )

  // Launch intent recovery UI
  const recPrompt = draftPolicy.resolveLaunchIntentRecoveryUi({
    intent_id: 'li_12345678',
    mux_step: 'succeeded',
    cli_step: 'succeeded',
    prompt_step: 'unknown',
    has_first_turn: true,
    status: 'reconciling',
    can_auto_retry: false,
    reconciling_prompt: true,
    lock_resend: true,
  })
  assert.equal(recPrompt.lockResend, true)
  assert.equal(recPrompt.canAutoRetry, false)
  assert.equal(recPrompt.bannerKey, 'newAgent.intentReconcilingPrompt')

  const recRetry = draftPolicy.resolveLaunchIntentRecoveryUi({
    intent_id: 'li_12345678',
    mux_step: 'proven_not_run',
    cli_step: 'proven_not_run',
    prompt_step: 'proven_not_run',
    has_first_turn: false,
    status: 'failed_retryable',
    can_auto_retry: true,
    reconciling_prompt: false,
    lock_resend: false,
  })
  assert.equal(recRetry.canAutoRetry, true)
  assert.equal(recRetry.lockResend, false)
}

// ============================================================================
// 3. Cold-start classification: zero-hook cold start + never nag herdr on tmux
// ============================================================================
{
  assert.equal(onboarding.classifyWorkbenchColdStart({ hosts: [] }).kind, 'no_hosts')

  const repairState = onboarding.classifyWorkbenchColdStart({
    hosts: [{ id: 1, name: 'legacy', auth: 'ask', access_state: 'legacy_ask' }],
  })
  assert.equal(repairState.kind, 'needs_host_repair')

  const tmuxReady = onboarding.classifyWorkbenchColdStart({
    hosts: [
      {
        id: 2,
        name: 'tmux-box',
        auth: 'key',
        access_state: 'ready',
        capabilities: { os: 'Linux', tmux: 'installed', tmux_version: '3.2a', herdr: 'missing', agents: { claude: 'installed' } },
      },
    ],
  })
  assert.equal(tmuxReady.kind, 'ready_for_draft', 'usable tmux host goes directly to draft without nagging herdr install')
  assert.equal(tmuxReady.mux, 'tmux')

  const needsMux = onboarding.classifyWorkbenchColdStart({
    hosts: [
      {
        id: 3,
        name: 'bare-box',
        auth: 'key',
        access_state: 'ready',
        capabilities: { os: 'Linux', tmux: 'missing', herdr: 'missing', agents: { claude: 'installed' } },
      },
    ],
    gatewayHerdrAvailable: true,
  })
  assert.equal(needsMux.kind, 'needs_mux_install')
  assert.equal(needsMux.canInstallHerdr, true)
}

// ============================================================================
// 4. Static wiring verification: Rail/Shell remove top-level 'keys' & i18n keys exist
// ============================================================================
{
  const workbenchSrc = readSrc('../src/workbench.tsx')
  assert.equal(workbenchSrc.includes("key: 'keys'"), false, 'Rail must not include top-level keys icon')
  const appSrc = readSrc('../src/app.tsx')
  assert.equal(appSrc.includes("key: 'keys'"), false, 'Shell/PhoneTabBar must not include top-level keys icon')
  assert.ok(appSrc.includes('HostsPage initialTab="keys"'), '/keys route renders inside HostsPage')

  const i18nSrc = readSrc('../src/i18n.ts')
  for (const k of [
    'settings.defaultHome',
    'newAgent.startWithDraft',
    'newAgent.startAndSend',
    'newAgent.intentReconcilingPrompt',
    'workbench.coldStart.divertedShells',
  ]) {
    assert.ok(i18nSrc.includes(`'${k}':`), `missing i18n key ${k}`)
  }
}

console.log('test-m3-workbench-draft: all assertions passed')
