// Round 2 Part B (#1-#11) unit & controller regression tests.
// Written TDD-first to reproduce each review finding before fixing.

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

function loadTs(relPath, stubs = {}) {
  let out = ts.transpileModule(readSrc(relPath), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  for (const [spec, url] of Object.entries(stubs)) {
    out = out.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  return `data:text/javascript;base64,${Buffer.from(out).toString('base64')}`
}

async function main() {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
  globalThis.document = { documentElement: { lang: 'zh-CN' }, hidden: false }
  globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }

  const bootRetryUrl = loadTs('../src/bootRetry.ts')
  const loadRetryUrl = loadTs('../src/loadRetry.ts', { './bootRetry': bootRetryUrl })
  const loadRetry = await import(loadRetryUrl)

  // --- #1: controller.reload() aborts in-flight GET, ignores stale response, fires new GET immediately ---
  {
    assert.equal(typeof loadRetry.isLoadRetryNoRetryStatus, 'function', '#1/#11: export isLoadRetryNoRetryStatus')
    let hasData = true
    const calls = []
    const applied = []
    const ctl = loadRetry.createLoadRetryController({
      load: (signal) =>
        new Promise((resolve, reject) => {
          calls.push({ signal, resolve, reject })
        }),
      hasData: () => hasData,
      isHidden: () => false,
      onSuccess: (v) => applied.push(v),
      onError: () => {},
    })
    assert.equal(typeof ctl.reload, 'function', '#1: LoadRetryController must provide reload()')

    // Start initial/background GET #1.
    ctl.trigger({ force: true })
    assert.equal(calls.length, 1)
    assert.equal(calls[0].signal.aborted, false)

    // Write succeeds while GET #1 is still in flight -> reload() must abort #1 and start GET #2 right away.
    ctl.reload()
    assert.equal(calls[0].signal.aborted, true, '#1: reload() must abort in-flight GET #1')
    assert.equal(calls.length, 2, '#1: reload() must immediately start GET #2')

    // Even if GET #1 resolves late (ignoring AbortSignal), its stale result must be discarded.
    calls[0].resolve('stale-before-write')
    await Promise.resolve()
    assert.deepEqual(applied, [], '#1: stale GET #1 resolved after reload() must be ignored')

    // GET #2 resolves with post-write data.
    calls[1].resolve('fresh-after-write')
    await Promise.resolve()
    assert.deepEqual(applied, ['fresh-after-write'], '#1: fresh GET #2 must apply cleanly')
    ctl.cancel()
  }

  // --- #2: thoughtTranslate sequence acquired at request start, stale GET discarded after PUT ---
  {
    const storageStub = 'data:text/javascript,export const local = { get: () => null, set: () => {} }; export const onClearUserStorage = () => () => {}; export const storageUser = () => 1;'
    const mockApiMod = []
    globalThis.__ttApiMock = (method, path, body) =>
      new Promise((resolve, reject) => {
        mockApiMod.push({ method, path, body, resolve, reject })
      })
    const apiStub = `data:text/javascript;base64,${Buffer.from(
      `export class ApiError extends Error { constructor(m, code, status) { super(m); this.code = code; this.status = status } }\n` +
      `export const api = (m, p, b) => globalThis.__ttApiMock(m, p, b);\n` +
      `export const onAuthChange = () => () => {};\n`,
    ).toString('base64')}`
    const ttUrl = loadTs('../src/terminal/thoughtTranslate.ts', {
      react: 'data:text/javascript,export const useEffect=()=>{};export const useSyncExternalStore=()=>0;',
      '../api': apiStub,
      '../storage': storageStub,
    })
    const tt = await import(ttUrl)
    assert.equal(typeof tt.beginTranslateConfigFetch, 'function', '#2: thoughtTranslate must export beginTranslateConfigFetch()')

    const token = tt.beginTranslateConfigFetch()
    const savedCfg = {
      enabled: true,
      mode: 'translate',
      target_lang: 'zh-CN',
      aux_source: 'user',
      active_source: 'user',
      active_model: 'gpt-4o-mini',
      org_aux: { configured: false, allow_user: true },
      base_url: 'https://llm.example.com/v1',
      model: 'gpt-4o-mini',
      has_key: true,
    }
    // PUT completes before the earlier GET resolves.
    assert.equal(tt.applyTranslateConfig(savedCfg), true)

    // Stale GET that started before PUT now resolves with enabled: false -> must be discarded!
    const applied = tt.applyTranslateConfig({ ...savedCfg, enabled: false }, token)
    assert.equal(applied, false, '#2: stale GET started before PUT must be discarded')
    assert.equal((await tt.ensureTranslateConfig(false))?.enabled, true, '#2: saved enabled=true must NOT be overwritten by stale GET')
    delete globalThis.__ttApiMock
  }

  // --- #11: startSubscriptionRefreshPoll stops immediately on 401/403/404 ---
  {
    const i18nStub = 'data:text/javascript,export const t = (k) => k; export const getLang = () => "en";'
    const subsUrl = loadTs('../src/terminal/subscriptions.ts', {
      '../i18n': i18nStub,
      '../loadRetry': loadRetryUrl,
    })
    const subs = await import(subsUrl)
    for (const status of [401, 403, 404]) {
      let scheduled = 0
      let stopped = 0
      let runNext = null
      subs.startSubscriptionRefreshPoll({
        active: true,
        intervalMs: 1000,
        maxMs: 40_000,
        isHidden: () => false,
        addVisibilityListener: () => () => {},
        setTimer: (fn) => {
          scheduled++
          runNext = fn
          return scheduled
        },
        clearTimer: () => {},
        onPoll: () => Promise.reject({ status }),
        onStop: () => {
          stopped++
        },
      })
      assert.equal(scheduled, 1)
      runNext()
      await new Promise((r) => setTimeout(r, 10))
      assert.equal(stopped, 1, `#11: subscription poll must stop on HTTP ${status}`)
      assert.equal(scheduled, 1, `#11: subscription poll must NOT schedule another timer after HTTP ${status}`)
    }
  }

  // --- #4 & #5: shared sessions poller & TerminalTabs rejected noteSessions / abort handling ---
  {
    const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
    const agentsSrc = readSrc('../src/terminal/agents.ts')
    assert.match(
      tabsSrc,
      /useSessionsFeed\(true,\s*5000\)/,
      '#4/#5: TerminalTabs must consume the shared sessions poller via useSessionsFeed',
    )
    assert.match(
      agentsSrc,
      /const sessionsCtl = createLoadRetryController<SessionInfo\[\]>\([\s\S]*?onError:[\s\S]*?noteSessions\(null, 0, reqSeq/,
      '#5: shared sessions poller must only call noteSessions(null, ...) inside createLoadRetryController onError (which ignores AbortError)',
    )
    assert.match(
      tabsSrc,
      /if \(feed\.raw === null\)[\s\S]*?if \(feed\.seq !== lastFeedSeqRef\.current \|\| !sessionsLoadedRef\.current\)[\s\S]*?if \(feed\.rawSeq !== lastRawSeqRef\.current\)/,
      '#4: TerminalTabs must ignore null/stale feed updates and follow rawSeq push updates without running keepTabs',
    )
  }

  // --- #3, #6, #7, #8, #9, #10, #11 source invariants ---
  {
    const settingsSrc = readSrc('../src/pages/Settings.tsx')
    const twoStepSrc = readSrc('../src/pages/TwoStep.tsx')
    const adminSrc = readSrc('../src/pages/Admin.tsx')
    const phase2Src = readSrc('../src/pages/AdminPhase2.tsx')
    const sysSrc = readSrc('../src/pages/AdminSystemSettings.tsx')
    const tokensSrc = readSrc('../src/pages/AccessTokens.tsx')
    const subsPageSrc = readSrc('../src/pages/Subscriptions.tsx')

    // #1: post-write refreshes use reload()
    assert.match(tokensSrc, /ctlRef\.current\?\.reload\(\)/, '#1: AccessTokens post-write refresh must use reload()')
    assert.match(twoStepSrc, /ctlRef\.current\?\.reload\(\)/, '#1: TwoStep post-write refresh must use reload()')
    assert.match(subsPageSrc, /ctlRef\.current\?\.reload\(\)/, '#1: Subscriptions reload event must use reload()')
    assert.match(adminSrc, /usersCtlRef\.current\?\.reload\(\)/, '#1: AdminUsersPage post-write refresh must use reload()')
    assert.match(adminSrc, /sessionsCtlRef\.current\?\.reload\(\)/, '#1: AdminUsersPage sessions post-write refresh must use reload()')
    assert.match(adminSrc, /tokensCtlRef\.current\?\.reload\(\)/, '#1: AdminUsersPage tokens post-write refresh must use reload()')

    // #3: Webhook preserves edits when dirty & keeps form when refresh fails
    assert.match(settingsSrc, /if \(!hasEditsRef\.current\)/, '#3: Webhook onSuccess must preserve form/drafts when user has edits')
    assert.match(
      settingsSrc,
      /if \(\(loadFailed && saved === null\) \|\| \(push\.view === 'load-failed' && push\.info === null\)\)/,
      '#3: Webhook refresh failure must keep form visible instead of replacing page with error',
    )

    // #6: narrowRefusals clears old refusals + ref on filter change
    assert.match(
      adminSrc,
      /const narrowRefusals = [\s\S]*?refusalsRef\.current = null[\s\S]*?setRefusals\(null\)/,
      '#6: narrowRefusals must clear previous filter results before loading new filter',
    )

    // #7: TwoStep & SSOSetting keep controls and show inline retry error when refresh fails after optimistic update
    assert.match(twoStepSrc, /failed && status !== null[\s\S]*?<LoadError/, '#7: TwoStep must show retryable error when post-action refresh fails')
    assert.match(settingsSrc, /failed && me !== null[\s\S]*?<LoadError/, '#7: SSOSetting must show retryable error when post-action refresh fails')

    // #8: UserDetailAside does NOT clear detail when only refreshKey changes
    assert.doesNotMatch(
      phase2Src,
      /detailRef\.current = null[\s\S]*?\}, \[user\.id, refreshKey\]\)/,
      '#8: UserDetailAside must NOT clear detail on refreshKey change',
    )

    // #9: SecurityPolicyRows uses parent-owned policy state instead of spawning a second controller
    assert.match(sysSrc, /<SecurityPolicyRows[\s\S]*?policy=\{securityPolicy\}/, '#9: AdminSystemSettings must pass securityPolicy to SecurityPolicyRows')
    assert.match(sysSrc, /policyCtlRef\.current\?\.markLoaded\(\)/, '#9: parent must invalidate stale security-policy GET on save')

    // #10: Desktop SettingsPage does not call usePushInfo() twice
    assert.doesNotMatch(
      settingsSrc,
      /export function SettingsPage\(\)[\s\S]{0,600}usePushInfo\(\)/,
      '#10: SettingsPage wrapper must not call usePushInfo() when rendering desktop SettingsWorkbench',
    )

    // #11: AdminSystemSettings disk poll stops on 401/403/404
    assert.match(
      sysSrc,
      /\.catch\(\(err\) => \{\s*if \(!cancelled && !isLoadRetryNoRetryStatus\(err\)\)/,
      '#11: AdminSystemSettings disk poll must stop on 401/403/404',
    )

    // --- Round 3 #1: Webhook delete resets optimistic saved.version to 0 so immediate PUT does not 409 ---
    assert.match(
      settingsSrc,
      /handleClear[\s\S]*?cleared:\s*WebhookConfigResponse[\s\S]*?version:\s*0\b/,
      'R3 #1: Webhook handleClear must reset optimistic version to 0 instead of keeping old saved.version',
    )

    // --- Round 3 #2: Webhook leave guard, desktop/mobile switch, and GET overwrite all use hasAnyWebhookEdits ---
    assert.match(
      settingsSrc,
      /const anyDirty = hasAnyWebhookEdits\(form, drafts, saved\)/,
      'R3 #2: WebhookSubpage must compute anyDirty via hasAnyWebhookEdits(form, drafts, saved)',
    )
    assert.match(
      settingsSrc,
      /hasEditsRef\.current = anyDirty[\s\S]*?onDirty\?\.\(anyDirty\)/,
      'R3 #2: WebhookSubpage must wire both hasEditsRef and onDirty through anyDirty',
    )

    // --- Round 3 #3: SecurityPolicyRows propagates PUT results to parent & patchBoot even if unmounted ---
    const secRowsBlock = phase2Src.slice(
      phase2Src.indexOf('export function SecurityPolicyRows'),
      phase2Src.indexOf('export function SecurityPolicyPanel'),
    )
    assert.match(
      secRowsBlock,
      /const commitPolicy =[\s\S]*?if \(mountedRef\.current && !isManaged\)[\s\S]*?onPolicyChangeRef\.current\?\.\(next\)/,
      'R3 #3: SecurityPolicyRows commitPolicy must call onPolicyChangeRef even when unmounted, skipping only local state',
    )
    assert.doesNotMatch(
      secRowsBlock,
      /api<AdminSecurityPolicy>\('PUT', '\/api\/admin\/security-policy'[\s\S]{0,120}if \(!mountedRef\.current\) return/,
      'R3 #3: SecurityPolicyRows PUT handlers must NOT return early on unmount before commitPolicy/patchBoot',
    )
    assert.doesNotMatch(
      secRowsBlock,
      /api<AdminSecurityPolicy>\('PUT', '\/api\/admin\/security-policy', \{ forbid_saved_password: true \}\)[\s\S]{0,120}if \(mountedRef\.current\) \{\s*commitPolicy\(updated\)/,
      'R3 #3: ForbidPasswordConfirmDialog onConfirm must call commitPolicy(updated) even when unmounted',
    )

    // --- Round 3 #4: TwoStep recovery code regeneration updates recovery_left to returned codes length ---
    assert.match(
      twoStepSrc,
      /const changed = \(on: boolean, recoveryLeft\?: number\)/,
      'R3 #4: TwoStep changed() must accept explicit recoveryLeft count',
    )
    assert.match(
      twoStepSrc,
      /api<\{ recovery_codes: string\[\] \}>\('POST', '\/api\/me\/totp\/recovery'[\s\S]{0,160}onDone\(Array\.isArray\(r\.recovery_codes\) \? r\.recovery_codes\.length : undefined\)/,
      'R3 #4: ConfirmDialog recovery must pass newly generated recovery_codes.length to onDone',
    )
  }

  console.log('test-round2-load-retry: all checks passed')
}

await main()
