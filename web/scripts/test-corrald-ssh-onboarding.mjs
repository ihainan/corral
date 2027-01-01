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

// 1. Pure onboarding eligibility logic across all corrald states & guards.
{
  assert.deepEqual([...CORRALD_ONBOARDING_ELIGIBLE_STATES].sort(), ['off', 'rebind', 'stopped'])

  for (const state of ['off', 'stopped', 'rebind']) {
    assert.equal(
      shouldPromptCorraldOnboarding(baseStatus({ state }), { adminDisabled: false, auth: 'key' }),
      true,
      `state=${state} should prompt onboarding`,
    )
  }

  for (const state of ['running', 'installing', 'updating', 'paused', 'lost', 'error', 'removing', 'remove_pending', 'incompatible']) {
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

// 2. HostEdit editing connection-tab banner guard logic.
{
  assert.equal(
    shouldShowHostEditCorraldBanner({
      editing: true,
      loaded: true,
      corraldRunning: false,
      adminDisabled: false,
      savedAuth: 'key',
      hasUnsavedConnChanges: false,
    }),
    true,
  )
  assert.equal(
    shouldShowHostEditCorraldBanner({
      editing: false,
      loaded: true,
      corraldRunning: false,
      adminDisabled: false,
      savedAuth: 'key',
      hasUnsavedConnChanges: false,
    }),
    false,
  )
  assert.equal(
    shouldShowHostEditCorraldBanner({
      editing: true,
      loaded: true,
      corraldRunning: true,
      adminDisabled: false,
      savedAuth: 'key',
      hasUnsavedConnChanges: false,
    }),
    false,
  )
  assert.equal(
    shouldShowHostEditCorraldBanner({
      editing: true,
      loaded: true,
      corraldRunning: false,
      adminDisabled: true,
      savedAuth: 'key',
      hasUnsavedConnChanges: false,
    }),
    false,
  )
  assert.equal(
    shouldShowHostEditCorraldBanner({
      editing: true,
      loaded: true,
      corraldRunning: false,
      adminDisabled: false,
      savedAuth: 'ask',
      hasUnsavedConnChanges: false,
    }),
    false,
  )
  assert.equal(
    shouldShowHostEditCorraldBanner({
      editing: true,
      loaded: true,
      corraldRunning: false,
      adminDisabled: false,
      savedAuth: 'key',
      hasUnsavedConnChanges: true,
    }),
    false,
  )
}

// 3. Target formatting & install payload helper.
{
  assert.equal(formatCorraldHostTarget({ name: 'gpu-01', username: 'dev', address: '10.0.0.9', port: 22 }), 'dev@10.0.0.9')
  assert.equal(formatCorraldHostTarget({ name: 'gpu-01', username: 'dev', address: '10.0.0.9', port: 2222 }), 'dev@10.0.0.9:2222')
  assert.equal(formatCorraldHostTarget({ name: 'gpu-01', username: '', address: '10.0.0.9', port: 22 }), 'gpu-01')

  assert.deepEqual(buildCorraldOnboardingInstallPayload({ state: 'off', manifest_hash: 'sha256-abc' }), {
    manifest_hash: 'sha256-abc',
  })
  assert.deepEqual(buildCorraldOnboardingInstallPayload({ state: 'rebind', manifest_hash: 'sha256-abc' }), {
    manifest_hash: 'sha256-abc',
    rebind: true,
  })
  assert.deepEqual(buildCorraldOnboardingInstallPayload({ state: 'rebind' }), { rebind: true })
  assert.deepEqual(buildCorraldOnboardingInstallPayload({ state: 'stopped' }), {})

  // 3b. Module-scoped cold-start corrald onboarding store: user isolation, subscription, and clear.
  clearActiveColdStartCorraldSteps()
  let notifications = 0
  const unsub = subscribeColdStartCorraldStep(() => {
    notifications++
  })
  const stepAlice = { host: { id: 11, name: 'alice-box' }, status: baseStatus({ state: 'off' }) }
  const stepBob = { host: { id: 22, name: 'bob-box' }, status: baseStatus({ state: 'rebind' }) }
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

// 5. CorraldOnboardingDialog component contract.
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
  assert.match(dlgSrc, /corraldSectionModel\(/)
  assert.match(dlgSrc, /corraldStepLabel\(/)
  assert.match(dlgSrc, /corraldFailureKind\(/)
  assert.match(dlgSrc, /corraldFailureText\(/)
  assert.match(dlgSrc, /buildDiagnostics\(/)
  assert.match(dlgSrc, /<CorraldReadmeDialog/)
  assert.match(dlgSrc, /<details className="corrald-onboard-details"/)
}

// 6. All three SSH onboarding touchpoints are wired properly.
{
  const hostEditSrc = readRel('../src/pages/HostEdit.tsx')
  assert.match(hostEditSrc, /import \{ CorraldOnboardingDialog \} from '\.\.\/components\/CorraldOnboardingDialog'/)
  assert.match(hostEditSrc, /getHostCorrald\(created\.id\)/)
  assert.match(hostEditSrc, /shouldPromptCorraldOnboarding\(st,/)
  assert.match(hostEditSrc, /shouldShowHostEditCorraldBanner\(\{/)
  assert.match(hostEditSrc, /corrald-onboard-banner/)
  assert.match(hostEditSrc, /setCorraldRunning\(true\)/)
  assert.match(hostEditSrc, /<CorraldOnboardingDialog/)

  const coldStartSrc = readRel('../src/components/ColdStartHostCard.tsx')
  assert.match(coldStartSrc, /import \{ CorraldOnboardingDialog \} from '\.\/CorraldOnboardingDialog'/)
  assert.match(coldStartSrc, /getHostCorrald\(created\.id\)/)
  assert.match(coldStartSrc, /shouldPromptCorraldOnboarding\(st,/)
  assert.match(coldStartSrc, /<CorraldOnboardingDialog[\s\S]*?inline/)
  assert.match(coldStartSrc, /corrald_running: installed \|\| host\.corrald_running/)

  // Regression: ColdStartHostCard supports controlled-or-uncontrolled corraldStep,
  // renders activeCorraldStep BEFORE needs_host_repair, latches onOnboardingHoldChange(true)
  // BEFORE POST /api/hosts, and releases it cleanly in finally (so stack resizes preserve onboarding).
  const corraldStepIdx = coldStartSrc.indexOf('if (activeCorraldStep)')
  const repairIdx = coldStartSrc.indexOf("if (mode === 'needs_host_repair'")
  assert.ok(corraldStepIdx > 0 && repairIdx > 0 && corraldStepIdx < repairIdx, 'if (activeCorraldStep) must appear before needs_host_repair branch')
  assert.match(coldStartSrc, /corraldStep\?: \{ host: Host; status: CorraldStatus \} \| null/)
  assert.match(coldStartSrc, /onCorraldStepChange\?: \(step: \{ host: Host; status: CorraldStatus \} \| null\) => void/)
  assert.match(coldStartSrc, /onOnboardingHoldChange\?: \(active: boolean\) => void/)
  const saveHostStart = coldStartSrc.indexOf('const saveHost = async')
  const saveHostEnd = coldStartSrc.indexOf('const runAutoKey = async')
  const saveHostSrc = coldStartSrc.slice(saveHostStart, saveHostEnd)
  const holdTrueIdx = saveHostSrc.indexOf('onOnboardingHoldChange?.(true)')
  const postHostIdx = saveHostSrc.indexOf("api<Host>('POST', '/api/hosts'")
  assert.ok(holdTrueIdx > 0 && postHostIdx > holdTrueIdx, 'saveHost must call onOnboardingHoldChange?.(true) BEFORE POST /api/hosts')
  assert.match(saveHostSrc, /updateCorraldStep\(\{ host: created, status: st! \}\)/)
  assert.match(saveHostSrc, /finally\s*\{\s*onOnboardingHoldChange\?\.\(false\)\s*\}/)
  assert.match(coldStartSrc, /updateCorraldStep\(null\)\s*onConnected\(/)

  // Regression: AgentsChat persists coldStartCorraldStep via module-scoped store so
  // <TerminalTabs> <-> mobile <AgentsChatGate> remounts across 720px on / or /agents
  // keep onboarding mounted on frame 1, while route exit to non-workbench paths clears it.
  const agentsChatSrc = readRel('../src/pages/AgentsChat.tsx')
  assert.match(agentsChatSrc, /const \[coldStartSavingHold, setColdStartSavingHold\] = useState\(false\)/)
  assert.match(
    agentsChatSrc,
    /const \[coldStartCorraldStep, setColdStartCorraldStep\] = useState<ActiveColdStartCorraldStep<Host> \| null>\(\(\) =>\s*getActiveColdStartCorraldStep<Host>\(userKey\),\s*\)/,
  )
  assert.match(agentsChatSrc, /subscribeColdStartCorraldStep\(\(\) => \{/)
  assert.match(
    agentsChatSrc,
    /if \(typeof window !== 'undefined' && !isAgentsWorkbenchPath\(window\.location\.pathname, getPrefs\(\)\.defaultHome\)\)\s*\{\s*setActiveColdStartCorraldStep\(userKey, null\)\s*\}/,
  )
  assert.match(agentsChatSrc, /const coldStartOnboardingHold = coldStartSavingHold \|\| coldStartCorraldStep !== null/)
  assert.match(agentsChatSrc, /if \(missingKind === 'empty_tabs'\)\s*\{\s*if \(!\(isFocused && coldStartOnboardingHold\)\)/)
  assert.match(agentsChatSrc, /const holdColdStart = isFocused && coldStartOnboardingHold/)
  assert.match(
    agentsChatSrc,
    /const coldStartMode: 'no_hosts' \| 'needs_host_repair' \| null = holdColdStart[\s\S]*?if \(coldStartMode\)/,
  )
  assert.match(agentsChatSrc, /mode=\{coldStartMode\}/)
  assert.match(agentsChatSrc, /unreadyHosts=\{!holdColdStart && coldStartMode === 'needs_host_repair' \? emptyHosts : undefined\}/)
  assert.match(agentsChatSrc, /corraldStep=\{coldStartCorraldStep\}/)
  assert.match(agentsChatSrc, /onCorraldStepChange=\{handleColdStartCorraldStepChange\}/)
  assert.match(agentsChatSrc, /onOnboardingHoldChange=\{setColdStartSavingHold\}/)
  assert.match(
    agentsChatSrc,
    /onConnected=\{\(created\) => \{\s*setColdStartSavingHold\(false\)\s*setActiveColdStartCorraldStep\(userKey, null\)\s*setColdStartCorraldStep\(null\)/,
  )
  const corraldApiSrc = readRel('../src/corraldApi.ts')
  assert.match(corraldApiSrc, /clearActiveColdStartCorraldSteps\(\)/, 'forgetCorraldCache must clear cold-start onboarding store on logout')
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
