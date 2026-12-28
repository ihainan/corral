import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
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

  // Honest permission mode capability alignment (P2-02):
  // Only agy accepts launch-time --mode on backend; claude/codex/opencode/devin
  // start in tool default and switch post-launch.
  const agyCaps = draftPolicy.getCliDraftCapabilities('agy')
  assert.deepEqual([...agyCaps.permissionModes], ['default', 'accept-edits', 'plan', 'auto'])
  assert.equal(agyCaps.permissionDisplay, 'selectable')
  for (const postOnly of ['claude', 'codex', 'opencode', 'devin']) {
    const caps = draftPolicy.getCliDraftCapabilities(postOnly)
    assert.deepEqual([...caps.permissionModes], ['default'], `${postOnly} launch permissionModes must be ['default']`)
    assert.equal(caps.permissionDisplay, 'post_launch_only')
  }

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
  const baseCtx = { hostId: 1, dir: '/home/dev/app', worktree: false, kind: 'agy', permissionMode: 'auto' }

  // (a) Host change resets auto-approve -> default
  const rHost = draftPolicy.resetHighRiskPermissionOnContextChange(baseCtx, {
    hostId: 2,
    dir: '/home/dev/app',
    worktree: false,
    kind: 'agy',
  })
  assert.equal(rHost.permissionMode, 'default')
  assert.equal(rHost.didResetHighRisk, true)
  assert.deepEqual(rHost.changedDimensions, ['host'])

  // (b) Directory change resets auto-approve -> default
  const rDir = draftPolicy.resetHighRiskPermissionOnContextChange(baseCtx, {
    hostId: 1,
    dir: '/home/dev/other',
    worktree: false,
    kind: 'agy',
  })
  assert.equal(rDir.permissionMode, 'default')
  assert.equal(rDir.didResetHighRisk, true)
  assert.deepEqual(rDir.changedDimensions, ['dir'])

  // (c) Worktree toggle resets auto-approve -> default
  const rWt = draftPolicy.resetHighRiskPermissionOnContextChange(baseCtx, {
    hostId: 1,
    dir: '/home/dev/app',
    worktree: true,
    kind: 'agy',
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

  // (e) Fresh "+" draft NEVER inherits high-risk auto-approve or pending launch intent,
  //     and leaves `kind` undefined when unseeded so per-host remembered CLI tool is honored
  const unseededFresh = draftPolicy.createFreshDraftState()
  assert.equal(unseededFresh.kind, undefined, 'unseeded fresh draft must leave kind undefined for host-remembered default')
  assert.equal(unseededFresh.permissionMode, 'default')
  const fresh = draftPolicy.createFreshDraftState({ kind: 'agy', permissionMode: 'auto', activeIntentId: 'li_old' })
  assert.equal(fresh.kind, 'agy')
  assert.equal(fresh.permissionMode, 'default')
  assert.equal(fresh.worktree, false)
  assert.equal(fresh.activeIntentId, undefined)
  assert.equal(fresh.pendingReqKey, undefined)
  assert.equal(fresh.launchRecovery, null)

  // (f) Non-high-risk mode preserved when supported by target tool (agy)
  const rSafe = draftPolicy.resetHighRiskPermissionOnContextChange(
    { hostId: 1, dir: '/home/dev/app', worktree: false, kind: 'agy', permissionMode: 'plan' },
    { hostId: 2, dir: '/home/dev/app', worktree: false, kind: 'agy' },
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
    'newAgent.permissionPostLaunch',
    'newAgent.intentReconcilingPrompt',
    'workbench.coldStart.divertedShells',
  ]) {
    assert.ok(i18nSrc.includes(`'${k}':`), `missing i18n key ${k}`)
  }

  // AST hook-order check on App() and all components in app.tsx (prevents React error #310):
  // Zero React hooks (use[A-Z]*) may appear after any conditional early return.
  const appSf = ts.createSourceFile('app.tsx', appSrc, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
  function isHookCall(node) {
    if (!ts.isCallExpression(node)) return false
    const expr = node.expression
    const name = ts.isIdentifier(expr) ? expr.text : ts.isPropertyAccessExpression(expr) ? expr.name.text : ''
    return /^use[A-Z]/.test(name)
  }
  let checkedAppFn = false
  function checkComponentBody(fnName, body) {
    if (!body || !ts.isBlock(body)) return
    let seenEarlyReturn = false
    for (const stmt of body.statements) {
      if (ts.isReturnStatement(stmt)) {
        seenEarlyReturn = true
        continue
      }
      if (ts.isIfStatement(stmt)) {
        let branchReturns = false
        const scanIf = (n) => {
          if (ts.isFunctionLike(n)) return
          if (ts.isReturnStatement(n)) branchReturns = true
          if (isHookCall(n)) {
            assert.fail(`Hook ${n.getText(appSf)} called conditionally inside if-statement in ${fnName}`)
          }
          ts.forEachChild(n, scanIf)
        }
        scanIf(stmt)
        if (branchReturns) seenEarlyReturn = true
        continue
      }
      const scanStmt = (n) => {
        if (ts.isFunctionLike(n)) return
        if (isHookCall(n) && seenEarlyReturn) {
          assert.fail(`Hook ${n.getText(appSf)} called after early return in ${fnName} (React error #310)`)
        }
        ts.forEachChild(n, scanStmt)
      }
      scanStmt(stmt)
    }
  }
  const walkApp = (node) => {
    if (ts.isFunctionDeclaration(node) && node.name && /^[A-Z]/.test(node.name.text)) {
      if (node.name.text === 'App') checkedAppFn = true
      checkComponentBody(node.name.text, node.body)
    }
    ts.forEachChild(node, walkApp)
  }
  walkApp(appSf)
  assert.equal(checkedAppFn, true, 'App() component must be verified for React hook order')

  // ColdStartHostCard API endpoint contract & complete removal of ad-hoc temporary SSH:
  const coldStartSrc = readSrc('../src/components/ColdStartHostCard.tsx')
  assert.ok(coldStartSrc.includes("'/api/hosts/test'"), 'ColdStartHostCard must call POST /api/hosts/test')
  assert.match(
    coldStartSrc,
    /'\/api\/hosts\/test',\s*\{\s*\.\.\.body,\s*verify_first_use:\s*true/,
    'R2-10: ColdStartHostCard runCheckAndSave must send verify_first_use: true',
  )
  assert.equal(coldStartSrc.includes("'/api/hosts/check'"), false, 'ColdStartHostCard must not call non-existent /api/hosts/check')
  assert.equal(coldStartSrc.includes('/api/adhoc/sessions'), false, 'ColdStartHostCard must not reference removed /api/adhoc/sessions')
  assert.equal(coldStartSrc.includes("'/api/sessions/adhoc'"), false, 'ColdStartHostCard must not call non-existent /api/sessions/adhoc')
  assert.equal(
    existsSync(fileURLToPath(new URL('../src/components/AdHocTerminalDialog.tsx', import.meta.url))),
    false,
    'AdHocTerminalDialog.tsx must be removed',
  )
  // ColdStartHostCard single-column card & key import state-machine regressions:
  assert.equal(coldStartSrc.includes('importOpen'), false, 'ColdStartHostCard must not use importOpen pseudo-toggle')
  assert.equal(coldStartSrc.includes('cold-start-rail'), false, 'ColdStartHostCard must remove marketing cold-start-rail')
  assert.match(
    coldStartSrc,
    /if\s*\(\s*auth === 'key' && importErr && !importPem\.trim\(\)\s*\)\s*\{\s*retryImportBtnRef\.current\?\.focus\(\)\s*return\s*\}/,
    'ColdStartHostCard handleSubmit must block submission on importErr without falling back to hidden credentialId',
  )
  assert.match(
    coldStartSrc,
    /key="retry-import-file"[\s\S]*?onClick=\{clearImportState\}/,
    'ColdStartHostCard importErr state must expose clearImportState button to return to existing key selector',
  )
  assert.ok(
    coldStartSrc.includes('key="import-file"') &&
      coldStartSrc.includes('key="generate-key"') &&
      coldStartSrc.includes('key="replace-file"') &&
      coldStartSrc.includes('key="retry-import-file"'),
    'ColdStartHostCard key action buttons must carry distinct React keys to prevent focus hijack on state transitions',
  )
  assert.match(
    coldStartSrc,
    /importNameEditedRef\.current && cur\.trim\(\) \? cur : nextStem/,
    'ColdStartHostCard must update auto-filled key name on replace unless user edited it',
  )
  assert.match(
    coldStartSrc,
    /const readPrivateKeyFile = \(file: File \| undefined\) => \{\s*if \(!file \|\| busy \|\| generatingKey\) return/,
    'ColdStartHostCard readPrivateKeyFile must ignore files while busy or generatingKey',
  )
  assert.match(
    coldStartSrc,
    /const handleDropKey = \(e: DragEvent<HTMLDivElement>\) => \{\s*setImportOver\(false\)\s*if \(!e\.dataTransfer\.files\.length\) return\s*e\.preventDefault\(\)\s*if \(busy \|\| generatingKey\) return/,
    'ColdStartHostCard handleDropKey must preventDefault and block drops while busy or generatingKey',
  )

  // newAgent.tsx write-ahead launch_intent ordering (P1-02) & remount reconciliation (P2-01) & honest permission copy (P2-02) & R2 fixes:
  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
  const postIntentIdx = newAgentSrc.indexOf("'/api/launch-intents'")
  const createMuxIdx = newAgentSrc.indexOf('await createMuxSession(')
  assert.ok(postIntentIdx > 0 && createMuxIdx > 0, 'newAgent.tsx must call both POST /api/launch-intents and createMuxSession')
  assert.ok(
    postIntentIdx < createMuxIdx,
    'POST /api/launch-intents MUST be awaited BEFORE createMuxSession() so remote host is not mutated before write-ahead registration',
  )
  assert.match(newAgentSrc, /await api<LaunchIntentStatusResponse>\(\s*'POST',\s*'\/api\/launch-intents'/, 'POST /api/launch-intents must be awaited, not fire-and-forget')
  assert.match(newAgentSrc, /mux_step:\s*'in_flight'/, 'R2-02: write-ahead launch_intent must mark mux_step=in_flight when creating mux')
  assert.match(newAgentSrc, /mux_step:\s*'succeeded'/, 'R2-02: launch_intent must update mux_step=succeeded after createMuxSession')
  assert.match(newAgentSrc, /activeIntentId:\s*activeIntentId \|\| undefined/, 'draft snapshot must persist activeIntentId across tab switches')
  assert.match(newAgentSrc, /pendingReqSig:\s*pendingReqSig \|\| undefined/, 'R2-03: draft snapshot must persist pendingReqSig across tab switches')
  assert.match(newAgentSrc, /sig:\s*initialDraft\?\.pendingReqSig \?\? ''/, 'R2-03: keyFor must hydrate pendingReqSig on remount')
  assert.match(newAgentSrc, /if \(intentLockResend\) return/, 'R2-03: startSession must hard-block when intentLockResend is active')
  assert.match(newAgentSrc, /initialDraft\?\.activeIntentId/, 'newAgent.tsx must reconcile persisted activeIntentId on remount')
  assert.match(newAgentSrc, /newAgent\.permissionPostLaunch/, 'newAgent.tsx must display honest post-launch permission notice for non-agy tools')

  // R2-08: agy (auto) -> claude -> agy must reset BOTH permissionMode === 'default' and agyMode === ''
  {
    let permissionMode = 'auto'
    let agyMode = 'auto'
    let kind = 'agy'
    const applyKindSwitch = (nextKind) => {
      const res = draftPolicy.resetHighRiskPermissionOnContextChange(
        { hostId: 1, dir: '/repo', worktree: false, kind, permissionMode },
        { hostId: 1, dir: '/repo', worktree: false, kind: nextKind },
      )
      kind = nextKind
      if (res.permissionMode !== permissionMode) {
        permissionMode = res.permissionMode
        if (res.permissionMode === 'default') agyMode = ''
        else if (kind === 'agy') agyMode = res.permissionMode
      } else if (kind !== 'agy' && agyMode !== '') {
        agyMode = ''
      }
    }
    applyKindSwitch('claude')
    assert.equal(permissionMode, 'default', 'R2-08: switching agy(auto) -> claude resets permissionMode')
    assert.equal(agyMode, '', 'R2-08: switching agy(auto) -> claude unconditionally clears agyMode')
    applyKindSwitch('agy')
    assert.equal(permissionMode, 'default', 'R2-08: switching back claude -> agy keeps permissionMode=default')
    assert.equal(agyMode, '', 'R2-08: switching back claude -> agy keeps agyMode empty')
    assert.match(
      newAgentSrc,
      /if \(res\.permissionMode === 'default'\)\s*\{\s*setAgyMode\(''\)/,
      'R2-08: newAgent.tsx must unconditionally clear agyMode whenever permissionMode resets to default',
    )
  }

  // R2-04: promptUnknown === true must never re-populate a sendable composer draft
  {
    const newAgentPol = await import(loadTs('../src/terminal/newAgentPolicy.ts'))
    assert.equal(
      newAgentPol.resolveNewAgentDraft({
        kind: 'devin',
        resume: '',
        fork: false,
        dialogFirst: 'deploy to staging',
        promptSent: false,
        promptUnknown: true,
        returnedPrompt: 'deploy to staging',
      }),
      '',
      'R2-04: promptUnknown=true must return empty draft (never dialogFirst or returnedPrompt)',
    )
    assert.equal(
      newAgentPol.resolveNewAgentDraft({
        kind: 'devin',
        resume: '',
        fork: false,
        dialogFirst: 'deploy to staging',
        promptSent: false,
        promptUnknown: false,
        returnedPrompt: 'deploy to staging',
      }),
      'deploy to staging',
      'R2-04: confirmed promptSent=false with promptUnknown=false still restores returnedPrompt',
    )
  }

  // R3-04: Remounting a Draft Tab hydrates hostId/sessionId/kind from initialDraft
  // and immediately resets high-risk permission if resolved host/dir/kind differs from saved draft
  {
    assert.match(newAgentSrc, /const draftHostId = initialHostId \?\? initialDraft\?\.hostId/, 'R3-04: hydrate hostId from initialDraft')
    assert.match(newAgentSrc, /const draftSessionId = initialSessionId \?\? initialDraft\?\.sessionId/, 'R3-04: hydrate sessionId from initialDraft')
    assert.match(newAgentSrc, /const draftKind = initialKind \?\? initialDraft\?\.kind/, 'R3-04: hydrate kind from initialDraft')
    assert.match(
      newAgentSrc,
      /const prevPermCtxRef = useRef\(\{\s*hostId:\s*initialDraft\?\.hostId \?\? activeHostId,\s*dir:\s*initialDraft\?\.dir \?\? dir,\s*worktree:\s*initialDraft\?\.worktree \?\? worktree,\s*kind:\s*initialDraft\?\.kind \?\? kind,\s*\}\)/,
      'R3-04: prevPermCtxRef must seed from initialDraft so remount fallback triggers high-risk reset',
    )
    // Behavioral simulation: saved draft had hostId=1, kind=agy, permissionMode=auto;
    // on remount Host 1 is gone so activeHostId resolves to 2 -> resets permissionMode=default & agyMode=''
    const savedDraft = { hostId: 1, dir: '/repo-a', worktree: false, kind: 'agy', permissionMode: 'auto' }
    let perm = savedDraft.permissionMode
    let agyM = 'auto'
    const resRemount = draftPolicy.resetHighRiskPermissionOnContextChange(
      { hostId: savedDraft.hostId, dir: savedDraft.dir, worktree: savedDraft.worktree, kind: savedDraft.kind, permissionMode: perm },
      { hostId: 2, dir: savedDraft.dir, worktree: savedDraft.worktree, kind: savedDraft.kind },
    )
    if (resRemount.permissionMode !== perm) {
      perm = resRemount.permissionMode
      if (resRemount.permissionMode === 'default') agyM = ''
    }
    assert.equal(resRemount.didResetHighRisk, true, 'R3-04: host fallback across remount must flag didResetHighRisk')
    assert.equal(perm, 'default', 'R3-04: host fallback across remount resets permissionMode to default')
    assert.equal(agyM, '', 'R3-04: host fallback across remount clears agyMode')
  }

  // R3-01 & R3-02: Already-succeeded or reconciling launch_intent must short-circuit before createMuxSession & clear first prompt
  assert.match(newAgentSrc, /const reg = await api<LaunchIntentStatusResponse>\(\s*'POST',\s*'\/api\/launch-intents'/, 'R3-01: startSession must inspect POST /api/launch-intents response')
  assert.match(newAgentSrc, /if \(reg && reg\.status === 'succeeded'\)/, 'R3-01: short-circuit when POST /api/launch-intents returns succeeded')
  assert.match(newAgentSrc, /if \(reg && reg\.status === 'reconciling' && \(reg\.cli_step === 'in_flight' \|\| reg\.cli_step === 'unknown'\)\)/, 'R3-01: lock resend and stop before createMuxSession when cli_step is in_flight/unknown')
  assert.match(newAgentSrc, /if \(intentSnap\.status === 'succeeded'\)\s*\{\s*setFirst\(''\)/, 'R3-02: remount reconciliation must clear first prompt when launch_intent already succeeded')

  // R3-05: prompt_unknown uses dedicated honest toast key present in both zh-CN and en i18n dictionaries
  assert.match(newAgentSrc, /r\.prompt_unknown \? 'newAgent\.devinPromptUnknown'/, 'R3-05: newAgent.tsx must use newAgent.devinPromptUnknown toast when prompt_unknown=true')
  assert.equal((i18nSrc.match(/'newAgent\.devinPromptUnknown':/g) || []).length, 2, 'R3-05: newAgent.devinPromptUnknown must exist in both zh-CN and en')
}

console.log('test-m3-workbench-draft: all assertions passed')
