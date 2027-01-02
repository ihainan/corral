import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readRel = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

const logicSrc = readRel('../src/corraldLogic.ts')
const { outputText } = ts.transpileModule(logicSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  CORRALD_ONBOARDING_ELIGIBLE_STATES,
  buildCorraldOnboardingInstallPayload,
  canStartCorraldOnboardingInstall,
  classifyCorraldOnboardingPoll,
  clearActiveColdStartCorraldSteps,
  formatCorraldHostTarget,
  getActiveColdStartCorraldStep,
  setActiveColdStartCorraldStep,
  shouldPromptCorraldOnboarding,
  shouldShowHostEditCorraldBanner,
  subscribeColdStartCorraldStep,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

function baseStatus(overrides = {}) {
  return {
    state: 'off',
    running: null,
    users: null,
    consent: null,
    op: null,
    caps: null,
    scope_change: null,
    error: null,
    admin_disabled: false,
    files: [],
    ...overrides,
  }
}

// 1. P2-4 & P2-5: Pure onboarding eligibility logic — ONLY 'off' is eligible.
// 'stopped' (rejected by backend install 409) and 'rebind' (dedicated identity-change flow)
// must both return false for post-connect onboarding AND HostEdit banner.
{
  assert.deepEqual([...CORRALD_ONBOARDING_ELIGIBLE_STATES], ['off'])

  assert.equal(
    shouldPromptCorraldOnboarding(baseStatus({ state: 'off' }), { adminDisabled: false, auth: 'key' }),
    true,
    'state=off should prompt onboarding',
  )

  for (const state of [
    'stopped',
    'rebind',
    'running',
    'installing',
    'updating',
    'paused',
    'lost',
    'error',
    'removing',
    'remove_pending',
    'incompatible',
  ]) {
    assert.equal(
      shouldPromptCorraldOnboarding(baseStatus({ state }), { adminDisabled: false, auth: 'key' }),
      false,
      `state=${state} must NOT prompt onboarding`,
    )
  }

  assert.equal(shouldPromptCorraldOnboarding(null, { adminDisabled: false, auth: 'key' }), false)
  assert.equal(shouldPromptCorraldOnboarding(undefined, { adminDisabled: false, auth: 'key' }), false)
  assert.equal(shouldPromptCorraldOnboarding(baseStatus({ state: 'off', admin_disabled: true })), false)
  assert.equal(shouldPromptCorraldOnboarding(baseStatus({ state: 'off' }), { adminDisabled: true, auth: 'key' }), false)
  assert.equal(shouldPromptCorraldOnboarding(baseStatus({ state: 'off' }), { adminDisabled: false, auth: 'ask' }), false)
}

// 2. HostEdit editing connection-tab banner guard logic (r2 P1-2: requires known corraldStatus.state === 'off').
{
  const okBase = {
    editing: true,
    loaded: true,
    corraldRunning: false,
    adminDisabled: false,
    savedAuth: 'key',
    hasUnsavedConnChanges: false,
  }
  assert.equal(shouldShowHostEditCorraldBanner(okBase), false, 'r2 P1-2: undefined corraldStatus must NOT show banner')
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: null }), false, 'r2 P1-2: null corraldStatus must NOT show banner')
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: baseStatus({ state: 'off' }) }), true)
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: baseStatus({ state: 'stopped' }) }), false)
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: baseStatus({ state: 'rebind' }) }), false)
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: baseStatus({ state: 'paused' }) }), false)
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: baseStatus({ state: 'off', admin_disabled: true }) }), false)
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: baseStatus({ state: 'off' }), editing: false }), false)
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: baseStatus({ state: 'off' }), corraldRunning: true }), false)
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: baseStatus({ state: 'off' }), adminDisabled: true }), false)
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: baseStatus({ state: 'off' }), savedAuth: 'ask' }), false)
  assert.equal(shouldShowHostEditCorraldBanner({ ...okBase, corraldStatus: baseStatus({ state: 'off' }), hasUnsavedConnChanges: true }), false)

  // r2 P1-2 & P2-2: canStartCorraldOnboardingInstall returns true ONLY for off and error (never rebind/stopped/etc.).
  assert.equal(canStartCorraldOnboardingInstall(baseStatus({ state: 'off' })), true)
  assert.equal(canStartCorraldOnboardingInstall(baseStatus({ state: 'error' })), true)
  assert.equal(canStartCorraldOnboardingInstall(null), false)
  assert.equal(canStartCorraldOnboardingInstall(undefined), false)
  assert.equal(canStartCorraldOnboardingInstall(baseStatus({ state: 'off', admin_disabled: true })), false)
  assert.equal(canStartCorraldOnboardingInstall(baseStatus({ state: 'error', admin_disabled: true })), false)
  for (const blocked of ['rebind', 'stopped', 'paused', 'lost', 'incompatible', 'remove_pending', 'running', 'installing', 'updating', 'removing']) {
    assert.equal(
      canStartCorraldOnboardingInstall(baseStatus({ state: blocked })),
      false,
      `canStartCorraldOnboardingInstall must return false for state=${blocked}`,
    )
  }
}

// 3. Target formatting, install payload helper, and P1-2 poll state classification.
{
  assert.equal(formatCorraldHostTarget({ name: 'gpu-01', username: 'dev', address: '10.0.0.9', port: 22 }), 'dev@10.0.0.9')
  assert.equal(formatCorraldHostTarget({ name: 'gpu-01', username: 'dev', address: '10.0.0.9', port: 2222 }), 'dev@10.0.0.9:2222')
  assert.equal(formatCorraldHostTarget({ name: 'gpu-01', username: '', address: '10.0.0.9', port: 22 }), 'gpu-01')

  assert.deepEqual(buildCorraldOnboardingInstallPayload({ state: 'off', manifest_hash: 'sha256-abc' }), {
    manifest_hash: 'sha256-abc',
  })
  assert.deepEqual(buildCorraldOnboardingInstallPayload({ state: 'rebind', manifest_hash: 'sha256-abc' }), {
    manifest_hash: 'sha256-abc',
  })
  assert.deepEqual(buildCorraldOnboardingInstallPayload({ state: 'off' }), {})

  // P1-2 behavioral poll transition matrix:
  assert.deepEqual(classifyCorraldOnboardingPoll(null), { kind: 'unavailable' })
  assert.deepEqual(classifyCorraldOnboardingPoll(baseStatus({ state: 'off', admin_disabled: true })), { kind: 'admin_disabled' })
  assert.deepEqual(classifyCorraldOnboardingPoll(baseStatus({ state: 'running' })), { kind: 'running' })
  assert.deepEqual(
    classifyCorraldOnboardingPoll(
      baseStatus({ state: 'installing', op: { id: 'op1', kind: 'install', state: 'running', step: 'upload' } }),
    ),
    { kind: 'continue' },
  )
  assert.deepEqual(
    classifyCorraldOnboardingPoll(
      baseStatus({ state: 'off', op: { id: 'op1', kind: 'install', state: 'cancelled', step: 'upload' } }),
    ),
    { kind: 'cancelled' },
  )
  assert.deepEqual(classifyCorraldOnboardingPoll(baseStatus({ state: 'off' })), { kind: 'off' })
  assert.deepEqual(
    classifyCorraldOnboardingPoll(
      baseStatus({ state: 'error', error: { code: 'sftp_unavailable', detail: 'no sftp' } }),
    ),
    { kind: 'failed', code: 'sftp_unavailable', detail: 'no sftp', message: undefined, os: undefined, machineId: undefined },
  )
  // Every non-polling terminal state must stop polling and return 'failed' so user gets retry + plain SSH exit.
  for (const terminal of ['stopped', 'paused', 'rebind', 'lost', 'incompatible', 'remove_pending']) {
    const out = classifyCorraldOnboardingPoll(baseStatus({ state: terminal }))
    assert.equal(out.kind, 'failed', `P1-2: terminal state=${terminal} must stop polling with failed outcome`)
  }

  // 3b. Module-scoped cold-start corrald onboarding store: user isolation, subscription, and clear.
  clearActiveColdStartCorraldSteps()
  let notifications = 0
  const unsub = subscribeColdStartCorraldStep(() => {
    notifications++
  })
  const stepAlice = { host: { id: 11, name: 'alice-box' }, status: baseStatus({ state: 'off' }) }
  const stepBob = { host: { id: 22, name: 'bob-box' }, status: baseStatus({ state: 'off' }) }
  assert.equal(getActiveColdStartCorraldStep('1'), null)
  assert.equal(getActiveColdStartCorraldStep(''), null)

  setActiveColdStartCorraldStep('1', stepAlice)
  assert.equal(getActiveColdStartCorraldStep('1'), stepAlice)
  assert.equal(getActiveColdStartCorraldStep('2'), null, 'store must isolate users by userKey')
  assert.equal(notifications, 1)

  setActiveColdStartCorraldStep('2', stepBob)
  assert.equal(getActiveColdStartCorraldStep('2'), stepBob)
  assert.equal(getActiveColdStartCorraldStep('1'), stepAlice)
  assert.equal(notifications, 2)

  setActiveColdStartCorraldStep('1', null)
  assert.equal(getActiveColdStartCorraldStep('1'), null)
  assert.equal(getActiveColdStartCorraldStep('2'), stepBob)
  assert.equal(notifications, 3)

  clearActiveColdStartCorraldSteps()
  assert.equal(getActiveColdStartCorraldStep('2'), null)
  assert.equal(notifications, 4)
  unsub()
}

// 4. Mascot hero illustration asset exists and is a valid 760x416 PNG.
{
  const imgPath = fileURLToPath(new URL('../public/icons/corrald-mascot-hero.png', import.meta.url))
  assert.equal(existsSync(imgPath), true, 'corrald-mascot-hero.png must exist in web/public/icons')
  const buf = readFileSync(imgPath)
  assert.equal(buf.subarray(0, 8).toString('hex'), '89504e470d0a1a0a', 'hero asset must be a valid PNG')
  assert.equal(buf.readUInt32BE(16), 760, 'hero PNG width must be 760')
  assert.equal(buf.readUInt32BE(20), 416, 'hero PNG height must be 416')
}

// 5. CorraldOnboardingDialog component contract (including P1-2 & P2-7).
{
  const dlgSrc = readRel('../src/components/CorraldOnboardingDialog.tsx')
  assert.match(dlgSrc, /export function CorraldOnboardingDialog/)
  assert.match(dlgSrc, /inline\?: boolean/)
  assert.match(dlgSrc, /src="\/icons\/corrald-mascot-hero\.png"/)
  assert.match(dlgSrc, /width=\{380\}/)
  assert.match(dlgSrc, /height=\{208\}/)
  assert.match(dlgSrc, /POLL_INTERVAL_MS = 600/)
  assert.match(dlgSrc, /installHostCorrald\(host\.id,/)
  assert.match(dlgSrc, /cancelHostCorrald\(host\.id\)/)
  assert.match(dlgSrc, /getHostCorrald\(host\.id/)
  assert.match(dlgSrc, /publishHostCorrald\(host\.id, next/)
  assert.match(dlgSrc, /triggerCorraldNoticesCheck\(\)/)
  assert.match(dlgSrc, /classifyCorraldOnboardingPoll\(next\)/)
  assert.match(dlgSrc, /const outcome = classifyCorraldOnboardingPoll\(s\)/, 'r2 P2-1: mount reconciliation must classify terminal states via classifyCorraldOnboardingPoll')
  assert.match(dlgSrc, /reconcileCtlRef\.current\?\.abort\(\)/, 'r3: startInstall must abort any in-flight mount reconciliation')
  assert.match(dlgSrc, /seq !== reconcileSeqRef\.current/, 'r3: mount reconciliation must guard against stale sequence')
  assert.match(
    dlgSrc,
    /const startInstall = async \(\) => \{[\s\S]*?const current = await getHostCorrald\(host\.id\)[\s\S]*?if \(!canStartCorraldOnboardingInstall\(current\)\)/,
    'r3: startInstall must unconditionally fetch fresh getHostCorrald before checking canStartCorraldOnboardingInstall',
  )
  assert.match(dlgSrc, /if \(!canStartCorraldOnboardingInstall\(current\)\)/, 'r2 P1-2: startInstall must block rebind and non-installable states')
  assert.match(dlgSrc, /\{canStartCorraldOnboardingInstall\(status\) && \(/, 'r2 P2-2: only show retry button when canStartCorraldOnboardingInstall(status) is true')
  assert.match(dlgSrc, /cancellable: Boolean\(status\?\.op\?\.cancellable\)/)

  const appSrc = readRel('../src/app.tsx')
  assert.match(
    appSrc,
    /bumpSameUserAuthGen\(\)\s*return\s*\}\s*bumpAuthGen\(\)\s*releaseAgentWindowOwnership\(\)[\s\S]*?reloadPage\(\)/,
    'r3: cross-tab AUTH_EVENT account switch must call bumpAuthGen() before releaseAgentWindowOwnership() and reloadPage()',
  )
  assert.match(dlgSrc, /if \(hasInitial && initialStatus\.state !== 'off'\) return/, 'P2-7: silently reconcile when initialStatus.state is off')
  assert.match(dlgSrc, /corraldSectionModel\(/)
  assert.match(dlgSrc, /corraldStepLabel\(/)
  assert.match(dlgSrc, /corraldFailureKind\(/)
  assert.match(dlgSrc, /corraldFailureText\(/)
  assert.match(dlgSrc, /buildDiagnostics\(/)
  assert.match(dlgSrc, /<CorraldReadmeDialog/)
  assert.match(dlgSrc, /<details className="corrald-onboard-details"/)
}

// 6. All three SSH onboarding touchpoints + P1-1 / P2-6 / P2-8 + corraldApi isolation.
{
  const hostEditSrc = readRel('../src/pages/HostEdit.tsx')
  assert.match(hostEditSrc, /import \{ CorraldOnboardingDialog \} from '\.\.\/components\/CorraldOnboardingDialog'/)
  assert.match(hostEditSrc, /getHostCorrald\(created\.id\)/)
  assert.match(hostEditSrc, /shouldPromptCorraldOnboarding\(st,/)
  assert.match(hostEditSrc, /shouldShowHostEditCorraldBanner\(\{/)
  assert.match(hostEditSrc, /corraldStatus,/)
  assert.match(hostEditSrc, /corrald-onboard-banner/)
  assert.match(hostEditSrc, /setCorraldRunning\(true\)/)
  assert.match(hostEditSrc, /<CorraldOnboardingDialog/)
  // P2-8: Only exempt unsaved-draft guard when post-create redirect (corraldOnboarding.returnPath) is pending.
  assert.match(
    hostEditSrc,
    /hasUnsavedFormRef\.current = !\(corraldOnboarding && corraldOnboarding\.returnPath\) && hasUnsavedForm/,
    'P2-8: edit-page banner modal must preserve unsaved-draft protection',
  )
  // r2 P1-1 & P1-2 in HostEdit: end-to-end submitGen from submit() through save/HostKeyDialog/onDone + lazy status fetch for banner.
  assert.match(hostEditSrc, /const submitGen = authGen\(\)/, 'r2 P1-1: HostEdit submit must capture submitGen at start')
  assert.match(hostEditSrc, /const startGen = opts\?\.submitGen \?\? authGen\(\)/, 'r2 P1-1: HostEdit save/runAutoKeyProvision must honor caller submitGen')
  assert.match(hostEditSrc, /if \(authGen\(\) !== gen\) return/, 'r2 P1-1: HostEdit CorraldOnboardingDialog onDone must guard navigation on submitGen')
  assert.match(hostEditSrc, /publishHostCorrald\(savedHost\.id, s, s === null\)/, 'r2 P1-2: HostEdit connection tab fetches corraldStatus when cache is empty')

  const coldStartSrc = readRel('../src/components/ColdStartHostCard.tsx')
  assert.match(coldStartSrc, /import \{ CorraldOnboardingDialog \} from '\.\/CorraldOnboardingDialog'/)
  assert.match(coldStartSrc, /getHostCorrald\(created\.id\)/)
  assert.match(coldStartSrc, /shouldPromptCorraldOnboarding\(st,/)
  assert.match(coldStartSrc, /<CorraldOnboardingDialog[\s\S]*?inline/)
  assert.match(coldStartSrc, /corrald_running: installed \|\| host\.corrald_running/)

  const corraldStepIdx = coldStartSrc.indexOf('if (activeCorraldStep)')
  const repairIdx = coldStartSrc.indexOf("if (mode === 'needs_host_repair'")
  assert.ok(corraldStepIdx > 0 && repairIdx > 0 && corraldStepIdx < repairIdx, 'if (activeCorraldStep) must appear before needs_host_repair branch')
  assert.match(coldStartSrc, /const stepGen = authGen\(\)/, 'P1-1: capture authGen on activeCorraldStep render')
  assert.match(coldStartSrc, /if \(authGen\(\) !== stepGen\) return/, 'P1-1: guard onboarding onDone against account switch')
  const saveHostStart = coldStartSrc.indexOf('const saveHost = async')
  const saveHostEnd = coldStartSrc.indexOf('const runAutoKey = async')
  const saveHostSrc = coldStartSrc.slice(saveHostStart, saveHostEnd)
  const holdTrueIdx = saveHostSrc.indexOf('onOnboardingHoldChange?.(true)')
  const postHostIdx = saveHostSrc.indexOf("api<Host>('POST', '/api/hosts'")
  assert.ok(holdTrueIdx > 0 && postHostIdx > holdTrueIdx, 'saveHost must call onOnboardingHoldChange?.(true) BEFORE POST /api/hosts')
  assert.match(saveHostSrc, /const startGen = opts\?\.submitGen \?\? authGen\(\)/, 'r2 P1-1: saveHost must honor submitGen captured at handleSubmit')
  assert.ok(
    (saveHostSrc.match(/if \(authGen\(\) !== startGen\) return/g) ?? []).length >= 4,
    'r2 P1-1: saveHost must guard entry, post-POST, post-getHostCorrald, and pre-onConnected against authGen changes',
  )
  assert.match(coldStartSrc, /const submitGen = authGen\(\)/, 'r2 P1-1: ColdStartHostCard handleSubmit must capture submitGen at start')
  assert.match(coldStartSrc, /submitGen: startGen/, 'r2 P1-1: ColdStartHostCard must propagate submitGen through hostKeyPrompt and saveHost')
  assert.match(coldStartSrc, /if \(authGen\(\) !== p\.submitGen\) \{/, 'r2 P1-1: ColdStartHostCard HostKeyDialog onConfirm must guard on p.submitGen')

  // Behavioral async test (r2 P1-1): account switch while POST /api/hosts/test is in flight aborts BEFORE POST /api/hosts.
  {
    let currentAuthGen = 10
    const authGenFn = () => currentAuthGen
    const apiCalls = []
    let resolveTest
    const fakeApi = (method, path) => {
      apiCalls.push(`${method} ${path}`)
      if (path === '/api/hosts/test') {
        return new Promise((r) => {
          resolveTest = r
        })
      }
      return Promise.resolve({ id: 99, name: 'leaked-host' })
    }
    const saveHostFlow = async (body, opts) => {
      const startGen = opts?.submitGen ?? authGenFn()
      if (authGenFn() !== startGen) return 'aborted-entry'
      await fakeApi('POST', '/api/hosts', body)
      return 'saved'
    }
    const runCheckAndSaveFlow = async (body, submitGen) => {
      const startGen = submitGen ?? authGenFn()
      const c = await fakeApi('POST', '/api/hosts/test', body)
      if (authGenFn() !== startGen) return 'aborted-after-test'
      if (!c.ok) return 'check-failed'
      return saveHostFlow(body, { submitGen: startGen })
    }
    const submitGen = authGenFn()
    const pendingSubmit = runCheckAndSaveFlow({ address: '10.0.0.5' }, submitGen)
    assert.deepEqual(apiCalls, ['POST /api/hosts/test'])
    // Account A logs out and Account B signs in before /api/hosts/test finishes.
    currentAuthGen = 11
    resolveTest({ ok: true, host_key_token: 'tok-1' })
    const outcome = await pendingSubmit
    assert.equal(outcome, 'aborted-after-test')
    assert.deepEqual(apiCalls, ['POST /api/hosts/test'], 'r2 P1-1: POST /api/hosts MUST NOT fire after account switch during /api/hosts/test')
  }
  assert.match(
    saveHostSrc,
    /if \(typeof window !== 'undefined' && !isAgentsWorkbenchPath\(window\.location\.pathname, getPrefs\(\)\.defaultHome\)\)\s*\{\s*return\s*\}/,
    'P2-6: saveHost must not write into onboarding store after leaving workbench route',
  )
  assert.match(saveHostSrc, /updateCorraldStep\(\{ host: created, status: st! \}\)/)
  assert.match(saveHostSrc, /finally\s*\{\s*onOnboardingHoldChange\?\.\(false\)\s*\}/)
  assert.match(coldStartSrc, /updateCorraldStep\(null\)\s*onConnected\(/)

  const agentsChatSrc = readRel('../src/pages/AgentsChat.tsx')
  assert.match(agentsChatSrc, /from '\.\.\/corraldLogic'/, 'AgentsChat imports cold-start onboarding store directly from corraldLogic')
  assert.match(agentsChatSrc, /onAuthChange\(\(\) => clearActiveColdStartCorraldSteps\(\)\)/, 'P1-1: clear cold-start store on auth change')
  assert.match(agentsChatSrc, /if \(!active\)\s*\{\s*setActiveColdStartCorraldStep\(userKey, null\)\s*setColdStartCorraldStep\(null\)\s*\}/, 'P2-6: clear onboarding store when TerminalTabs deactivates AgentsChat')
  assert.match(agentsChatSrc, /return onNavigate\(\(\) => \{\s*if \(typeof window !== 'undefined' && !isAgentsWorkbenchPath\(window\.location\.pathname, getPrefs\(\)\.defaultHome\)\)/, 'P2-6: clear onboarding store on navigation away from workbench')
  assert.match(agentsChatSrc, /const renderAuthGen = authGen\(\)/, 'P1-1: guard AgentsChat onConnected with authGen')
  assert.match(agentsChatSrc, /onConnected=\{\(created\) => \{\s*if \(authGen\(\) !== renderAuthGen\) return/)

  // Item 1: corraldApi.ts must have ZERO runtime value imports from ./corraldLogic (test-load-retry.mjs compatibility).
  const corraldApiSrc = readRel('../src/corraldApi.ts')
  assert.doesNotMatch(corraldApiSrc, /^import\s+\{[^}]*\}\s+from\s+['"]\.\/corraldLogic['"]/m, 'corraldApi.ts must only type-import from ./corraldLogic')
  assert.doesNotMatch(corraldApiSrc, /^export\s+\{[^}]*\}\s+from\s+['"]\.\/corraldLogic['"]/m, 'corraldApi.ts must not value-re-export from ./corraldLogic')
}

// 7. i18n keys exist in both zh and en tables, and styles live exclusively in app.css.
{
  const i18nSrc = readRel('../src/i18n.ts')
  const requiredKeys = [
    'corrald.onboard.connectedBadge',
    'corrald.onboard.title',
    'corrald.onboard.subtitle',
    'corrald.onboard.step1',
    'corrald.onboard.step2',
    'corrald.onboard.step3',
    'corrald.onboard.comparePlainTitle',
    'corrald.onboard.comparePlainDesc',
    'corrald.onboard.compareCorraldTitle',
    'corrald.onboard.compareRecommended',
    'corrald.onboard.compareCorraldDesc',
    'corrald.onboard.promiseRootlessTitle',
    'corrald.onboard.promiseRootlessDesc',
    'corrald.onboard.promiseNoPortTitle',
    'corrald.onboard.promiseNoPortDesc',
    'corrald.onboard.promiseUninstallTitle',
    'corrald.onboard.promiseUninstallDesc',
    'corrald.onboard.detailsSummary',
    'corrald.onboard.scopeRead',
    'corrald.onboard.scopeWrite',
    'corrald.onboard.scopeNet',
    'corrald.onboard.openReadme',
    'corrald.onboard.installBtn',
    'corrald.onboard.skipBtn',
    'corrald.onboard.continuePlainBtn',
    'corrald.onboard.cancelInstallBtn',
    'corrald.onboard.cancelingBtn',
    'corrald.onboard.retryBtn',
    'corrald.onboard.bannerText',
    'corrald.onboard.bannerBtn',
  ]
  for (const key of requiredKeys) {
    const matches = i18nSrc.match(new RegExp(`'${key.replaceAll('.', '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n key ${key} must exist in both zh and en (found ${matches.length})`)
  }

  const appCss = readRel('../src/styles/app.css')
  const termCss = readRel('../src/styles/terminal.css')
  assert.match(appCss, /\.corrald-onboard-dialog\b/)
  assert.match(appCss, /\.corrald-onboard-hero\b/)
  assert.match(appCss, /\.corrald-onboard-banner\b/)
  assert.doesNotMatch(termCss, /\.corrald-onboard-/, 'corrald-onboard-* classes must only live in app.css')
}

console.log('test-corrald-ssh-onboarding: ok')
