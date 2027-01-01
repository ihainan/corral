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

  // Rail primary order: agents -> inbox -> terminals -> hosts (-> recordings), NO 'keys'
  const nav = routePolicy.workbenchPrimaryNavItems({ defaultHome: 'agents', showTerminals: true, showRecordings: true })
  assert.deepEqual(
    nav.map((x) => x.key),
    ['agents', 'inbox', 'terminals', 'hosts', 'recordings'],
  )
  assert.equal(nav.some((x) => x.key === 'keys'), false)
  assert.equal(routePolicy.primaryNavHref('inbox', 'agents'), '/inbox')
  assert.equal(routePolicy.activeNavForPath('/inbox', 'agents'), 'inbox')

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

  // All five startable agents use direct_send first message delivery
  for (const kind of ['claude', 'codex', 'agy', 'opencode', 'devin']) {
    const caps = draftPolicy.getCliDraftCapabilities(kind)
    assert.equal(caps.supportsModel, true)
    assert.equal(caps.firstMessageDelivery, 'direct_send', `${kind} must use direct_send firstMessageDelivery`)
  }
  assert.equal(draftPolicy.getCliDraftCapabilities('devin').effortDisplay, 'tool_default')
  assert.equal(draftPolicy.getCliDraftCapabilities('claude').effortDisplay, 'selectable')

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

  // Honest launch button copy: all 5 agents auto-send initial prompt on new conversation
  assert.equal(
    draftPolicy.resolveLaunchButtonCopyKey({ kind: 'claude', hasFirstMessage: false, tabMode: 'new' }),
    'newAgent.start',
  )
  for (const kind of ['claude', 'codex', 'agy', 'opencode', 'devin']) {
    assert.equal(
      draftPolicy.resolveLaunchButtonCopyKey({ kind, hasFirstMessage: true, tabMode: 'new' }),
      'newAgent.startAndSend',
      `${kind} with first message on new tab must show newAgent.startAndSend`,
    )
  }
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
  // (preferring saved user-picked draft overrides over initial ask props)
  // and immediately resets high-risk permission if resolved host/dir/kind differs from saved draft
  {
    assert.match(newAgentSrc, /const draftHostId = hasDraftSessionOverride[\s\S]*?initialDraft\?\.hostId/, 'R3-04: hydrate hostId from initialDraft')
    assert.match(newAgentSrc, /const draftSessionId = initialDraft\?\.sessionId \|\| initialSessionId/, 'R3-04: hydrate sessionId from initialDraft first')
    assert.match(newAgentSrc, /const draftKind = initialDraft\?\.kind \?\? initialKind/, 'R3-04: hydrate kind from initialDraft first')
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

  // ============================================================================
  // 5. Wave-4 fixes: Draft Tab auto-focus, ColdStart field error routing,
  //    discovered pure-shell sessions in NewAgent, generalized Trust + Startup
  //    Update cards, and obs_* /seen HTTP 400 prevention
  // ============================================================================
  const newAgentPol = await import(loadTs('../src/terminal/newAgentPolicy.ts'))
  const livePol = await import(loadTs('../src/terminal/liveTerminalPolicy.ts'))
  const chatSrc = readSrc('../src/pages/AgentsChat.tsx')
  const replySrc = readSrc('../src/terminal/ReplyDialog.tsx')
  const agyCardsSrc = readSrc('../src/terminal/AgyNativeCards.tsx')

  // 5.1 Task 1: NewAgentDraftPane auto-focus on launch & background toast when switched away
  assert.equal(
    newAgentPol.shouldAutoFocusArriving({
      arrivingKey: '1|corral|pane1',
      focusedKey: 'draft:t1',
      originFocusedKey: 'draft:t1',
      originOnPhoneList: false,
      onPhoneList: false,
      forStarted: true,
    }),
    true,
    'Task 1: staying on Draft Tab at launch completion must auto-focus new agent tab',
  )
  assert.equal(
    newAgentPol.shouldAutoFocusArriving({
      arrivingKey: '1|corral|pane1',
      focusedKey: '1|other|pane9',
      originFocusedKey: 'draft:t1',
      originOnPhoneList: false,
      onPhoneList: false,
      forStarted: true,
    }),
    false,
    'Task 1: switching away from Draft Tab while submitting must preserve current tab & show toast',
  )
  assert.match(
    chatSrc,
    /onDone=\{\(s, pane, first, p, meta\) => \{\s*started\(s, pane, first, p, \{ \.\.\.meta, originFocusedKey: tabKey, originOnPhoneList: false \}\)\s*if \(!workbenchActiveRef\.current\) \{\s*deferredCloseTabsRef\.current\.add\(tabIdToClose\)\s*\} else \{\s*closeTabs\(new Set\(\[tabIdToClose\]\)\)\s*\}\s*\}\}/,
    'Task 1: NewAgentDraftPane onDone must call started(..., { ...meta, originFocusedKey: tabKey, originOnPhoneList: false }) BEFORE deferredCloseTabsRef / closeTabs',
  )
  assert.match(
    chatSrc,
    /onOpen=\{\(s, pane\) => \{\s*choose\(\{ s, pane, key: agentKey\(s, pane\) \}, 'tab'\)\s*closeTabs\(new Set\(\[tabIdToClose\]\)\)\s*\}\}/,
    'Task 1: NewAgentDraftPane onOpen must call choose BEFORE closeTabs',
  )

  // 5.2 Task 2: ColdStartHostCard field-level error routing
  assert.equal(onboarding.coldStartErrorField('address', 'key'), 'address')
  assert.equal(onboarding.coldStartErrorField('address', 'password'), 'address')
  assert.equal(onboarding.coldStartErrorField('port', 'key'), 'port')
  assert.equal(onboarding.coldStartErrorField('username', 'key'), 'username')
  assert.equal(onboarding.coldStartErrorField('password', 'password'), 'password')
  assert.equal(onboarding.coldStartErrorField('install_password', 'password'), 'password')
  assert.equal(onboarding.coldStartErrorField('password', 'key'), '')
  assert.equal(onboarding.coldStartErrorField('credential_id', 'key'), 'credential_id')
  assert.equal(onboarding.coldStartErrorField('credential_id', 'password'), '')
  assert.equal(onboarding.coldStartErrorField('unknown_field', 'key'), '')
  assert.equal(onboarding.coldStartErrorField(undefined, 'key'), '')
  assert.match(coldStartSrc, /coldStartErrorField\(r\.field, auth\)/, 'Task 2: runAutoKey !r.ok must route via coldStartErrorField')
  assert.match(coldStartSrc, /coldStartErrorField\(c\.field, auth\)/, 'Task 2: runCheckAndSave !c.ok must route via coldStartErrorField')
  assert.equal(
    (coldStartSrc.match(/coldStartErrorField\(err instanceof ApiError \? err\.field : undefined, auth\)/g) || []).length,
    2,
    'Task 2: runAutoKey and runCheckAndSave catch blocks must route ApiError.field via coldStartErrorField',
  )

  // 5.3 Task 3: Discovered 0-agent pure-shell herdr / tmux sessions in NewAgentDraftPane
  {
    const shells = [
      { host_id: 1, host_name: '192.168.100.230', mux_kind: 'herdr', session_name: 'corral-v2-preexist', panes: 1 },
      { host_id: 1, host_name: '192.168.100.230', mux_kind: 'herdr', session_name: 'default', panes: 1 },
      { host_id: 1, host_name: '192.168.100.230', mux_kind: 'herdr', session_name: 'already-attached', attached_session_id: 's-att', panes: 1 },
      { host_id: 1, host_name: '192.168.100.230', mux_kind: 'tmux', session_name: 'work', session_id: '$2', socket_path: '/tmp/tmux-1/default', panes: 2 },
      { host_id: 1, host_name: '192.168.100.230', mux_kind: 'tmux', session_name: 'dup-tmux', session_id: '$9', socket_path: '/tmp/tmux-1/default', panes: 1 },
      { host_id: 2, host_name: 'other-box', mux_kind: 'herdr', session_name: 'extra', panes: 1 },
    ]
    const existing = [
      { id: 's-1', host_id: 1, persistence: 'herdr', mux_session: '' }, // matches herdr 'default'
      { id: 's-2', host_id: 1, persistence: 'tmux', mux_session: 'renamed', tmux_session_id: '$9', tmux_socket: '/tmp/tmux-1/default' }, // matches tmux $9
    ]
    const filtered = newAgentPol.filterAttachableDiscoveredShells(shells, existing, { eligibleHostIds: new Set([1, 2]) })
    assert.deepEqual(
      filtered.map((x) => `${x.host_id}:${x.mux_kind}:${x.session_name}`),
      ['1:herdr:corral-v2-preexist', '1:tmux:work', '2:herdr:extra'],
      'Task 3: must surface unattached 0-agent herdr/tmux shells and dedup default herdr + attached + existing tmux',
    )
    const locked = newAgentPol.filterAttachableDiscoveredShells(shells, existing, { hostLock: 1 })
    assert.deepEqual(
      locked.map((x) => x.session_name),
      ['corral-v2-preexist', 'work'],
      'Task 3: hostLock must scope discovered shells',
    )
    assert.deepEqual(
      newAgentPol.buildDiscoveredShellOpenChoice({ host_id: 1, host_name: 'h', mux_kind: 'herdr', session_name: 'default' }),
      { kind: 'herdr', name: '' },
    )
    assert.deepEqual(
      newAgentPol.buildDiscoveredShellOpenChoice({ host_id: 1, host_name: 'h', mux_kind: 'herdr', session_name: 'corral-v2-preexist' }),
      { kind: 'herdr', name: 'corral-v2-preexist' },
    )
    assert.deepEqual(
      newAgentPol.buildDiscoveredShellOpenChoice({ host_id: 1, host_name: 'h', mux_kind: 'tmux', session_name: 'work', session_id: '$2', socket_path: '/tmp/sock' }),
      { kind: 'tmux', name: 'work', session_id: '$2', tmux_socket: '/tmp/sock' },
    )
    const optVal = newAgentPol.discoveredShellOptionValue(shells[0])
    assert.equal(newAgentPol.isDiscoveredShellChoice(optVal), true)
    assert.equal(newAgentPol.isDiscoveredShellChoice('s-1'), false)
    const matched = newAgentPol.findMatchingDiscoveredShellForName(filtered, {
      hostId: 1,
      createKind: 'herdr_new',
      name: 'corral-v2-preexist',
    })
    assert.equal(matched?.session_name, 'corral-v2-preexist')
    assert.match(newAgentSrc, /'\/api\/discovered-shells'/, 'Task 3: newAgent.tsx must fetch /api/discovered-shells')
    assert.match(newAgentSrc, /filterAttachableDiscoveredShells\(/, 'Task 3: newAgent.tsx must filter discovered shells')
    assert.match(newAgentSrc, /buildDiscoveredShellOpenChoice\(/, 'Task 3: newAgent.tsx must attach discovered shells via POST /api/sessions')
  }

  // 5.4 Task 4: Generalized AgyWorkspaceTrustCard (agy/claude/codex) & StartupUpdateSkipCard
  {
    const HEX16 = 'a'.repeat(16)
    for (const a of ['agy', 'claude', 'codex']) {
      assert.equal(
        livePol.canUseTrustCard({ code: 'workspace_trust', agent: a, workspacePath: '/repo', trustDigest: HEX16 }),
        true,
        `Task 4: canUseTrustCard must accept ${a}`,
      )
    }
    assert.equal(
      livePol.canUseTrustCard({ code: 'workspace_trust', agent: 'devin', workspacePath: '/repo', trustDigest: HEX16 }),
      false,
    )
    assert.match(agyCardsSrc, /export function StartupUpdateSkipCard\(/, 'Task 4: StartupUpdateSkipCard exported')
    assert.match(agyCardsSrc, /data-card-kind=\{kind\}/, 'Task 4: renderCardShell sets data-card-kind from kind')
    assert.match(agyCardsSrc, /'agy_workspace_trust'/, 'Task 4: keep agy_workspace_trust card kind')
    assert.match(agyCardsSrc, /'startup_update'/, 'Task 4: startup_update card kind')
    assert.match(agyCardsSrc, /data-update-action="skip"/, 'Task 4: startup_update skip action attribute')
    assert.match(agyCardsSrc, /data-update-action="terminal"/, 'Task 4: startup_update terminal action attribute')
    assert.match(replySrc, /skipUpdate\?: \(body: \{ update_digest: string; pid\?: number; start\?: number \}\) => Promise<\{ ok\?: boolean \}>/, 'Task 4: ReplyTarget.skipUpdate typed')
    assert.equal((replySrc.match(/\/skip-update/g) || []).length, 2, 'Task 4: both herdrTarget and convoTarget must wire /skip-update')
    assert.equal(
      (replySrc.match(/screen\.prompt_kind === 'startup_update'/g) || []).length,
      2,
      'Task 4: both modal ReplyDialog and InlineReply must detect startup_update',
    )
    assert.equal(
      (replySrc.match(/<StartupUpdateSkipCard/g) || []).length,
      2,
      'Task 4: both modal ReplyDialog and InlineReply must render StartupUpdateSkipCard',
    )
    assert.match(replySrc, /\(agent\.agent === 'agy' \|\| agent\.agent === 'claude' \|\| agent\.agent === 'codex'\)/, 'Task 4: modal ReplyDialog trust card supports agy/claude/codex')
    assert.match(replySrc, /\(target\.agent === 'agy' \|\| target\.agent === 'claude' \|\| target\.agent === 'codex'\)/, 'Task 4: InlineReply trust card supports agy/claude/codex')
    assert.match(chatSrc, /<AgyWorkspaceTrustCard[\s\S]*?agent=\{convoBindAgent\}/, 'Task 4: AgentsChat passes convoBindAgent to AgyWorkspaceTrustCard')
    for (const k of [
      'agy.trust.descForAgent',
      'agy.trust.exitDescForAgent',
      'startup.update.title',
      'startup.update.desc',
      'startup.update.descForAgent',
      'startup.update.skip',
      'startup.update.skipping',
      'startup.update.screenChanged',
      'startup.update.notWaiting',
      'newAgent.useExistingSession',
    ]) {
      assert.equal((i18nSrc.match(new RegExp(`'${k.replace(/\./g, '\\.')}':`, 'g')) || []).length, 2, `Task 4 i18n parity for ${k}`)
    }
  }

  // 5.5 Task 5: Prevent HTTP 400 on POST /api/sessions/obs_.../herdr/panes/.../seen
  assert.match(
    chatSrc,
    /function seenIfNone\([^)]*\)\s*\{\s*if \(!v\.sid \|\| v\.sid\.startsWith\('obs_'\) \|\| !\(v\.round > 0\)\) return/,
    'Task 5: seenIfNone must guard against obs_* sessions and non-positive round',
  )
  assert.match(
    chatSrc,
    /const seenRound = row\?\.a\.round \?\? 0\s*const canSeen =\s*\(herdr \|\| cur\.s\.persistence === 'tmux'\) &&\s*!!row &&\s*seenRound > 0 &&\s*\(isStandaloneExited \|\| !cur\.s\.id\.startsWith\('obs_'\)\)/,
    'Task 5: canSeen must require round > 0 and exclude non-standalone obs_* sessions',
  )
  assert.match(
    chatSrc,
    /if \(!sid \|\| sid\.startsWith\('obs_'\) \|\| !\(round > 0\)\) return\s*api\(\s*'POST',\s*`\/api\/sessions\/\$\{sid\}\/herdr\/panes\/\$\{encodeURIComponent\(pane\)\}\/seen`/,
    'Task 5: doneKey effect must guard /herdr/panes/.../seen against obs_* and round <= 0',
  )

  // ============================================================================
  // 6. codex-review r1 fixes (P1-01, P1-02, P2-01)
  // ============================================================================
  const palettePol = await import(
    loadTs('../src/paletteLogic.ts', [
      ["import { resolveAgentDisplayStatus } from './terminal/sideState'", 'const resolveAgentDisplayStatus = () => ({ mark: "", bgNote: "" })'],
    ]),
  )

  // P1-01: startSession shares hasLaunchTarget with submitDisabled so immediate
  // submit while attaching a discovered shell never silently drops.
  assert.match(
    newAgentSrc,
    /const hasLaunchTarget = Boolean\(sess \|\| selectedDiscoveredShell \|\| \(createKind && selectedNewHost\)(?:\s*\|\|\s*hasAcpHostTarget)?\)/,
    'P1-01: newAgent.tsx must define shared hasLaunchTarget including selectedDiscoveredShell',
  )
  assert.match(
    newAgentSrc,
    /const startSession = async[\s\S]*?if \(!hasLaunchTarget\) return/,
    'P1-01: startSession entry guard must check !hasLaunchTarget instead of rejecting selectedDiscoveredShell',
  )
  assert.match(
    newAgentSrc,
    /const submitDisabled =[\s\S]*?!hasLaunchTarget \|\|/,
    'P1-01: submitDisabled must reuse hasLaunchTarget',
  )

  // P1-02: Draft tab remount preserves pending discovered-shell target AND
  // attached/created tmux inSessionTargetIds across tab switches.
  {
    const pendingShell = {
      host_id: 7,
      host_name: 'dev-box',
      mux_kind: 'tmux',
      session_name: 'preexist-tmux',
      session_id: '$4',
      socket_path: '/tmp/tmux-1000/default',
    }
    const pendingVal = newAgentPol.discoveredShellOptionValue(pendingShell)
    // Branch A1: before attach completes, resolveInitialAgentSession preserves discovered shell choice
    const resolvedPending = palettePol.resolveInitialAgentSession({
      herdrs: [{ id: 's-other', host_id: 7 }],
      initialHostId: 7,
      initialSessionId: pendingVal,
      currentSessionId: 's-other',
    })
    assert.deepEqual(
      resolvedPending,
      { sid: pendingVal, hostMissing: false },
      'P1-02 Branch A: resolveInitialAgentSession must preserve pending discovered-shell sid instead of falling back to s-other',
    )
    // Branch A2: if attach completed in background while away, findExistingSessionForDiscoveredShell matches live session
    const liveAttached = [
      { id: 's-other', host_id: 7, persistence: 'tmux', mux_session: 'other', tmux_socket: '' },
      { id: 's-attached-b', host_id: 7, persistence: 'tmux', mux_session: 'preexist-tmux', tmux_session_id: '$4', tmux_socket: '' },
    ]
    const matchedLive = newAgentPol.findExistingSessionForDiscoveredShell(liveAttached, pendingShell)
    assert.equal(matchedLive?.id, 's-attached-b', 'P1-02 Branch A: must reconcile pending discovered shell against already-attached session')

    // Branch B: DraftTabSnapshot preserves discoveredShellTarget & inSessionTargetIds across remount,
    // while createFreshDraftState() starts clean with null/undefined.
    const freshSnap = draftPolicy.createFreshDraftState()
    assert.equal(freshSnap.discoveredShellTarget, null)
    assert.equal(freshSnap.inSessionTargetIds, undefined)
    const seededSnap = draftPolicy.createFreshDraftState({
      discoveredShellTarget: pendingShell,
      inSessionTargetIds: ['s-attached-b'],
    })
    assert.deepEqual(seededSnap.discoveredShellTarget, pendingShell)
    assert.deepEqual(seededSnap.inSessionTargetIds, ['s-attached-b'])
    assert.match(newAgentSrc, /discoveredShellTarget:/, 'P1-02: onDraftChange must persist discoveredShellTarget')
    assert.match(newAgentSrc, /inSessionTargetIds: inSessionTargetIds\.length > 0 \? inSessionTargetIds : undefined/, 'P1-02: onDraftChange must persist inSessionTargetIds')
    assert.match(
      newAgentSrc,
      /inSessionTargetIds\.includes\(targetSess\.id\)/,
      'P1-02 Branch B: useInSession must check persisted inSessionTargetIds across remount',
    )
    assert.match(
      newAgentSrc,
      /const \[discoveredShellsLoaded, setDiscoveredShellsLoaded\] = useState\(false\)/,
      'P1-02 Branch A: track discoveredShellsLoaded so pending discovered shell survives until fetch resolves',
    )
  }

  // P2-01: Default tmux socket equivalence (/tmp/tmux-<uid>/default & /private/tmp/tmux-<uid>/default === "")
  // while keeping custom sockets strictly isolated.
  {
    assert.equal(newAgentPol.normalizeComparableTmuxSocket(''), '')
    assert.equal(newAgentPol.normalizeComparableTmuxSocket(undefined), '')
    assert.equal(newAgentPol.normalizeComparableTmuxSocket('/tmp/tmux-1000/default'), '')
    assert.equal(newAgentPol.normalizeComparableTmuxSocket('/private/tmp/tmux-501/default'), '')
    assert.equal(newAgentPol.normalizeComparableTmuxSocket('/tmp/tmux-1000/custom'), '/tmp/tmux-1000/custom')
    assert.equal(newAgentPol.normalizeComparableTmuxSocket('/var/run/tmux-team.sock'), '/var/run/tmux-team.sock')
    assert.equal(newAgentPol.normalizeComparableTmuxSocket('team'), 'team')

    const defaultSocketShell = {
      host_id: 1,
      host_name: 'box',
      mux_kind: 'tmux',
      session_name: 'preexist',
      session_id: '$3',
      socket_path: '/tmp/tmux-1000/default',
    }
    const macDefaultSocketShell = {
      host_id: 1,
      host_name: 'mac',
      mux_kind: 'tmux',
      session_name: 'mac-work',
      session_id: '$5',
      socket_path: '/private/tmp/tmux-501/default',
    }
    const customSocketShell = {
      host_id: 1,
      host_name: 'box',
      mux_kind: 'tmux',
      session_name: 'preexist',
      session_id: '$8',
      socket_path: '/tmp/tmux-1000/custom',
    }

    // Dedup against existing session whose tmux_socket is ""
    const deduped = newAgentPol.filterAttachableDiscoveredShells(
      [defaultSocketShell, macDefaultSocketShell, customSocketShell],
      [
        { id: 's-def', host_id: 1, persistence: 'tmux', mux_session: 'preexist', tmux_socket: '' },
        { id: 's-mac', host_id: 1, persistence: 'tmux', mux_session: 'mac-work', tmux_socket: '' },
      ],
    )
    assert.deepEqual(
      deduped.map((x) => `${x.session_name}@${x.socket_path}`),
      ['preexist@/tmp/tmux-1000/custom'],
      'P2-01: default socket shells must dedup against "" sessions while custom socket stays distinct',
    )

    // Matching for 409 session_name_taken / "Use existing session" when host.tmux_socket is ""
    const hitDefault = newAgentPol.findMatchingDiscoveredShellForName([defaultSocketShell, customSocketShell], {
      hostId: 1,
      createKind: 'tmux_new',
      name: 'preexist',
      listedSocket: '',
    })
    assert.equal(hitDefault?.socket_path, '/tmp/tmux-1000/default', 'P2-01: "" listedSocket must match /tmp/tmux-1000/default')

    const hitCustom = newAgentPol.findMatchingDiscoveredShellForName([defaultSocketShell, customSocketShell], {
      hostId: 1,
      createKind: 'tmux_new',
      name: 'preexist',
      listedSocket: '/tmp/tmux-1000/custom',
    })
    assert.equal(hitCustom?.socket_path, '/tmp/tmux-1000/custom', 'P2-01: custom listedSocket must match only custom socket')

    const missOtherCustom = newAgentPol.findMatchingDiscoveredShellForName([defaultSocketShell, customSocketShell], {
      hostId: 1,
      createKind: 'tmux_new',
      name: 'preexist',
      listedSocket: '/tmp/tmux-1000/other',
    })
    assert.equal(missOtherCustom, undefined, 'P2-01: unmatched custom socket must not match default or another custom socket')
  }

  // ============================================================================
  // 7. codex-review r2 polish (P1-04, P1-02 sub-cases A/B, P1-01 residual P2)
  // ============================================================================
  {
    // P1-04: Exact tmux session_id disambiguation — when both sides have tmux
    // session_id ($2 vs $3), unequal IDs MUST NOT match even with same session_name!
    const oldTmuxSess = {
      id: 's-old',
      host_id: 1,
      persistence: 'tmux',
      mux_session: 'work',
      tmux_session_id: '$2',
      tmux_socket: '/tmp/tmux-1000/default',
    }
    const recreatedShell = {
      host_id: 1,
      host_name: 'box',
      mux_kind: 'tmux',
      session_name: 'work',
      session_id: '$3',
      socket_path: '/tmp/tmux-1000/default',
    }
    assert.equal(
      newAgentPol.findExistingSessionForDiscoveredShell([oldTmuxSess], recreatedShell),
      undefined,
      'P1-04: tmux $2 vs $3 with identical session_name must NOT cross-match',
    )
    const keptRecreated = newAgentPol.filterAttachableDiscoveredShells([recreatedShell], [oldTmuxSess])
    assert.equal(keptRecreated.length, 1, 'P1-04: recreated tmux $3 must remain listed as attachable')
    // When one side lacks session_id, fallback to session_name still works:
    const namelessIdSess = { id: 's-noid', host_id: 1, persistence: 'tmux', mux_session: 'work', tmux_socket: '' }
    assert.equal(
      newAgentPol.findExistingSessionForDiscoveredShell([namelessIdSess], recreatedShell)?.id,
      's-noid',
      'P1-04: fallback to session_name still applies when one side lacks session_id',
    )

    // P1-02 Sub-case A: Terminal-origin draft where user switched session A -> B
    // prioritizes initialDraft.sessionId / userPickedSession over stale ask props.
    const snapWithOverride = draftPolicy.createFreshDraftState({
      hostId: 2,
      sessionId: 's-B',
      userPickedSession: true,
      createdSessions: [{ id: 's-B', host_id: 2, host_name: 'h2', state: 'running', created_at: 1, viewers: 0, cols: 120, rows: 36, title: '', persistence: 'tmux', mux_session: 'work' }],
    })
    assert.equal(snapWithOverride.userPickedSession, true)
    assert.equal(snapWithOverride.createdSessions?.length, 1)
    assert.match(
      newAgentSrc,
      /const hasDraftSessionOverride = Boolean\(\s*initialDraft\?\.userPickedSession \|\|\s*\(initialDraft\?\.sessionId && initialDraft\.sessionId !== initialSessionId\) \|\|\s*initialDraft\?\.discoveredShellTarget,\s*\)/,
      'P1-02 Sub-case A: hasDraftSessionOverride must detect user-changed draft session over terminal ask props',
    )
    assert.match(
      newAgentSrc,
      /const \[terminalUserPicked, setTerminalUserPicked\] = useState\(\(\) => hasDraftSessionOverride\)/,
      'P1-02 Sub-case A: terminalUserPicked must initialize from hasDraftSessionOverride so terminal effect does not revert sid',
    )
    // P1-02 Sub-case B: createdSessions persists in DraftTabSnapshot and hydrates on remount
    assert.match(
      newAgentSrc,
      /const \[createdSessions, setCreatedSessions\] = useState<SessionInfo\[\]>\(\(\) =>\s*initialDraft\?\.createdSessions \? \[\.\.\.initialDraft\.createdSessions\] : \[\],\s*\)/,
      'P1-02 Sub-case B: createdSessions must hydrate from initialDraft.createdSessions on remount',
    )
    assert.match(
      newAgentSrc,
      /createdSessions: createdSessions\.length > 0 \? createdSessions : undefined/,
      'P1-02 Sub-case B: onDraftChange must persist createdSessions',
    )

    // P1-01 Residual P2: attachDiscoveredShellSession caches resolved SessionInfo
    // in attachedShellByOptRef and checks allSessionsRef so a completed eager attach
    // during preflight/launch-intents never triggers a second POST /api/sessions.
    assert.match(
      newAgentSrc,
      /const attachedShellByOptRef = useRef\(new Map<string, SessionInfo>\(\)\)/,
      'P1-01 P2: attachDiscoveredShellSession must cache resolved SessionInfo by optVal',
    )
    assert.match(
      newAgentSrc,
      /const cachedAttached = attachedShellByOptRef\.current\.get\(optVal\)\s*if \(cachedAttached\) \{\s*return Promise\.resolve\(cachedAttached\)\s*\}\s*const alreadyLive = findExistingSessionForDiscoveredShell\(allSessionsRef\.current, sh\)/,
      'P1-01 P2: attachDiscoveredShellSession must reuse cached or live attached session before issuing POST /api/sessions',
    )

    // r3 P1-02 refinement: __corral_new_herdr__ / __corral_new_tmux__ + newSessionName
    // and temporarily unavailable user-picked sessionId survive draft remount
    // without falling back to resolveInitialAgentSession (A/C).
    const newHerdrDraft = draftPolicy.createFreshDraftState({
      hostId: 2,
      sessionId: '__corral_new_herdr__',
      newSessionName: 'feature-x',
      userPickedSession: true,
    })
    assert.equal(newHerdrDraft.sessionId, '__corral_new_herdr__')
    assert.equal(newHerdrDraft.newSessionName, 'feature-x')
    assert.equal(newHerdrDraft.userPickedSession, true)
    const reconnectingDraft = draftPolicy.createFreshDraftState({
      hostId: 2,
      sessionId: 's-reconnecting-B',
      userPickedSession: true,
    })
    assert.equal(reconnectingDraft.sessionId, 's-reconnecting-B')
    assert.equal(draftPolicy.createFreshDraftState().newSessionName, '')
    assert.match(
      newAgentSrc,
      /if \(!parent && hasDraftSessionOverride && initialDraft\?\.sessionId\) \{\s*return initialDraft\.sessionId\s*\}/,
      'r3 P1-02: sid useState must directly preserve user-overridden initialDraft.sessionId (including __corral_new_* and temporarily reconnecting sessions)',
    )
    assert.match(
      newAgentSrc,
      /const \[newSessionName, setNewSessionName\] = useState\(\(\) => initialDraft\?\.newSessionName \?\? ''\)/,
      'r3 P1-02: newSessionName must hydrate from initialDraft.newSessionName on remount',
    )
    assert.match(
      newAgentSrc,
      /newSessionName: newSessionName \|\| undefined/,
      'r3 P1-02: onDraftChange must persist newSessionName',
    )
  }
}

console.log('test-m3-workbench-draft: all assertions passed')
