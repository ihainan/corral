import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

function loadTs(relPath, extraImports = {}) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const logicUrl = loadTs('../src/pages/translateSettingsLogic.ts', { '../i18n': i18nUrl })
const logic = await import(logicUrl)

// 1. i18n keys exist in zh-CN and en, with no exclamation marks.
{
  const keys = [
    'settings.translateSource',
    'settings.translateSourceOrg',
    'settings.translateSourceUser',
    'settings.translateActiveOrg',
    'settings.translateActiveUser',
    'settings.translateActiveNone',
    'settings.translateLockedByAdmin',
    'settings.translateLockedHint',
    'settings.translateLockedUnconfigured',
    'settings.translateOrgModelLabel',
    'settings.translateOrgModelHint',
    'settings.translateOrgBadge',
    'settings.translateUserBadge',
    'settings.translateLockedBadge',
    'error.aux_llm_locked',
    'error.aux_llm_not_configured',
  ]
  for (const lang of ['zh-CN', 'en']) {
    i18n.setLang(lang)
    for (const k of keys) {
      assert.ok(i18n.hasKey(k), `missing ${lang} key ${k}`)
      const v = i18n.t(k)
      assert.ok(!v.includes('!') && !v.includes('！'), `${lang} key ${k} must not contain exclamation marks: ${v}`)
    }
  }
  i18n.setLang('zh-CN')
}

// 2. State 1: Organization model not configured -> identical to legacy user-only UI.
{
  const cfg = {
    enabled: true,
    mode: 'translate',
    target_lang: 'zh-CN',
    aux_source: '',
    active_source: 'user',
    active_model: 'deepseek-flash',
    org_aux: { configured: false, allow_user: true },
    base_url: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    has_key: false,
  }
  const src = logic.initialSelectedSource(cfg)
  assert.equal(src, 'user')
  const ui = logic.resolveTranslateUiState(cfg, src, cfg.base_url)
  assert.equal(ui.kind, 'user_only')
  assert.equal(ui.showSourceSelector, false)
  assert.equal(ui.showPersonalForm, true)
  assert.equal(ui.showOrgModelRow, false)
  assert.equal(ui.locked, false)
  assert.equal(ui.badgeTone, 'warn')
  assert.equal(logic.needsPersonalApiKey(cfg), true)

  // Saving personal connection when org is NOT configured still persists aux_source='user'.
  const userOnlySave = logic.buildUserTranslateSavePatch(cfg, {
    mode: 'translate',
    targetLang: 'zh-CN',
    source: 'user',
    baseUrl: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    apiKey: 'sk-personal-first',
  })
  assert.equal(userOnlySave.aux_source, 'user')
}

// 3. State 2: Organization default configured and user override allowed.
{
  const cfg = {
    enabled: true,
    mode: 'summarize',
    target_lang: 'zh-CN',
    aux_source: '',
    active_source: 'org',
    active_model: 'qwen3-8b',
    org_aux: { configured: true, model: 'qwen3-8b', allow_user: true },
    base_url: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    has_key: false,
  }
  assert.equal(logic.initialSelectedSource(cfg), 'org')
  assert.equal(logic.needsPersonalApiKey(cfg), false)

  // Selecting org default hides personal URL/key form and shows org model only.
  const uiOrg = logic.resolveTranslateUiState(cfg, 'org')
  assert.equal(uiOrg.kind, 'org_available')
  assert.equal(uiOrg.showSourceSelector, true)
  assert.equal(uiOrg.showPersonalForm, false)
  assert.equal(uiOrg.showOrgModelRow, true)
  assert.equal(uiOrg.orgModel, 'qwen3-8b')
  assert.ok(uiOrg.activeLabel.includes('组织默认') && uiOrg.activeLabel.includes('qwen3-8b'))

  const orgSave = logic.buildUserTranslateSavePatch(cfg, {
    mode: 'translate',
    targetLang: 'en',
    source: 'org',
    baseUrl: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    apiKey: '',
  })
  assert.deepEqual(orgSave, { mode: 'translate', target_lang: 'en', aux_source: 'org' })

  const orgTest = logic.buildUserTranslateTestPayload(cfg, {
    mode: 'summarize',
    targetLang: 'zh-CN',
    source: 'org',
    baseUrl: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    apiKey: '',
  })
  assert.deepEqual(orgTest, { aux_source: 'org', mode: 'summarize', target_lang: 'zh-CN' })

  // Switching to "my own connection" shows personal form and marks dirty.
  const uiUser = logic.resolveTranslateUiState(cfg, 'user', 'https://custom.example/v1')
  assert.equal(uiUser.showPersonalForm, true)
  assert.equal(uiUser.showOrgModelRow, false)
  assert.equal(
    logic.isTranslateFormDirty(cfg, {
      mode: 'summarize',
      targetLang: 'zh-CN',
      source: 'user',
      baseUrl: cfg.base_url,
      model: cfg.model,
      apiKey: '',
    }),
    true,
  )
  const userSave = logic.buildUserTranslateSavePatch(cfg, {
    mode: 'summarize',
    targetLang: 'zh-CN',
    source: 'user',
    baseUrl: 'https://custom.example/v1',
    model: 'my-model',
    apiKey: 'sk-mine',
  })
  assert.deepEqual(userSave, {
    mode: 'summarize',
    target_lang: 'zh-CN',
    aux_source: 'user',
    base_url: 'https://custom.example/v1',
    model: 'my-model',
    api_key: 'sk-mine',
  })
}

// 4. State 3: Locked by administrator.
{
  const cfg = {
    enabled: true,
    mode: 'translate',
    target_lang: 'zh-CN',
    aux_source: 'user', // preserved in DB for unlock, ignored while locked
    active_source: 'org',
    active_model: 'qwen3-8b',
    org_aux: { configured: true, model: 'qwen3-8b', allow_user: false },
    base_url: '',
    model: '',
    has_key: false,
  }
  assert.equal(logic.initialSelectedSource(cfg), 'org')
  const ui = logic.resolveTranslateUiState(cfg, 'user')
  assert.equal(ui.kind, 'locked')
  assert.equal(ui.locked, true)
  assert.equal(ui.showSourceSelector, false)
  assert.equal(ui.showPersonalForm, false)
  assert.equal(ui.showOrgModelRow, true)
  assert.equal(ui.badgeText, '管理员已统一配置')
  assert.ok(ui.activeLabel.includes('组织默认') && ui.activeLabel.includes('qwen3-8b'))

  // Save patch while locked never sends base_url / model / api_key / aux_source.
  const lockedSave = logic.buildUserTranslateSavePatch(cfg, {
    mode: 'summarize',
    targetLang: 'en',
    source: 'user',
    baseUrl: 'https://evil.example/v1',
    model: 'evil',
    apiKey: 'sk-evil',
  })
  assert.deepEqual(lockedSave, { mode: 'summarize', target_lang: 'en' })
  assert.deepEqual(logic.canSubmitTranslateForm(cfg, { source: 'org', baseUrl: '', model: '' }), {
    canSave: true,
    canTest: true,
  })

  // Locked without org configured disables testing and shows unconfigured warning.
  const lockedNoOrg = {
    ...cfg,
    active_source: 'none',
    active_model: '',
    org_aux: { configured: false, allow_user: false },
  }
  const uiNoOrg = logic.resolveTranslateUiState(lockedNoOrg, 'org')
  assert.equal(uiNoOrg.showLockedUnconfigured, true)
  assert.equal(logic.canSubmitTranslateForm(lockedNoOrg, { source: 'org', baseUrl: '', model: '' }).canTest, false)
}

// 5. thoughtTranslate store: stable refresh reference (no infinite effect loop) +
//    conn_version cache isolation + stale in-flight response never writes back after switch.
{
  let apiHandler = null
  const mockApiUrl = `data:text/javascript;base64,${Buffer.from(`
    export class ApiError extends Error {
      constructor(status, code, message) { super(message); this.status = status; this.code = code; }
    }
    export function onAuthChange() {}
    export function api(method, path, body) {
      return globalThis.__testTranslateApi(method, path, body)
    }
  `).toString('base64')}`

  const effects = []
  const mockReactUrl = `data:text/javascript;base64,${Buffer.from(`
    export function useSyncExternalStore(_sub, snap) { return snap() }
    export function useEffect(fn) { globalThis.__testEffects.push(fn) }
  `).toString('base64')}`

  globalThis.__testEffects = effects
  const ttUrl = loadTs('../src/terminal/thoughtTranslate.ts', {
    react: mockReactUrl,
    '../api': mockApiUrl,
  })
  const tt = await import(ttUrl)

  // 5a. useTranslateConfig().refresh is referentially identical across renders.
  const r1 = tt.useTranslateConfig()
  const r2 = tt.useTranslateConfig()
  assert.equal(r1.refresh, r2.refresh, 'refresh function reference must stay stable across renders')
  assert.equal(r1.refresh, tt.refreshTranslateConfig)

  // 5b. Stale in-flight translation from connection A must NOT write back after switching to connection B.
  const cfgA = {
    enabled: true,
    mode: 'translate',
    target_lang: 'zh-CN',
    aux_source: 'org',
    active_source: 'org',
    active_model: 'shared-model',
    conn_version: 'org:1111111111111111',
    org_aux: { configured: true, model: 'shared-model', allow_user: true },
    base_url: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    has_key: false,
  }
  const cfgB = {
    ...cfgA,
    conn_version: 'org:2222222222222222',
  }

  let resolveBatchA
  let batchCalls = 0
  globalThis.__testTranslateApi = (method, path) => {
    if (method === 'GET' && path === '/api/me/translate') {
      return Promise.resolve(cfgA)
    }
    if (method === 'PUT' && path === '/api/me/translate') {
      return Promise.resolve(cfgB)
    }
    if (method === 'POST' && path === '/api/translate/thoughts') {
      batchCalls++
      if (batchCalls === 1) {
        return new Promise((resolve) => {
          resolveBatchA = resolve
        })
      }
      return Promise.resolve({
        target_lang: 'zh-CN',
        results: [{ hash: 'h', status: 'ok', text: '来自新连接B的译文' }],
      })
    }
    throw new Error(`unexpected api ${method} ${path}`)
  }

  await tt.ensureTranslateConfig(true)
  const sampleText = 'Checking stale in-flight thought translation responses across connection switches.'
  effects.length = 0
  tt.useThoughtTranslation(sampleText, { active: true, priority: true })
  for (const fn of effects) fn()
  assert.equal(batchCalls, 1, 'connection A batch started')

  // Switch connection to B while A is still in flight.
  await tt.saveTranslateConfig({ aux_source: 'org' })

  // Now resolve the stale connection A response.
  resolveBatchA({
    target_lang: 'zh-CN',
    results: [{ hash: 'h', status: 'ok', text: '来自旧连接A的过期译文' }],
  })
  await new Promise((r) => setTimeout(r, 20))

  // Rendering under connection B must NOT see A's stale text; it should trigger a fresh request for B.
  effects.length = 0
  const stBefore = tt.useThoughtTranslation(sampleText, { active: true, priority: true })
  assert.notEqual(stBefore.text, '来自旧连接A的过期译文', 'stale response from A leaked into B cache')
  for (const fn of effects) fn()
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(batchCalls, 2, 'connection B must issue its own request')
  const stAfter = tt.useThoughtTranslation(sampleText, { active: true, priority: true })
  assert.equal(stAfter.status, 'done')
  assert.equal(stAfter.text, '来自新连接B的译文')

  // 5c. Race condition regression: GET A starts (in-flight) -> PUT B completes -> GET A resolves late.
  //     The stale GET A response MUST be discarded and MUST NOT roll back config from B to A.
  let resolveGetA
  const cfgPutB = {
    ...cfgB,
    mode: 'summarize',
    target_lang: 'en',
    conn_version: 'org:3333333333333333',
  }
  const cfgStaleA = {
    ...cfgA,
    mode: 'translate',
    target_lang: 'zh-CN',
    conn_version: 'org:1111111111111111',
  }
  globalThis.__testTranslateApi = (method, path) => {
    if (method === 'GET' && path === '/api/me/translate') {
      return new Promise((resolve) => {
        resolveGetA = resolve
      })
    }
    if (method === 'PUT' && path === '/api/me/translate') {
      return Promise.resolve(cfgPutB)
    }
    throw new Error(`unexpected api ${method} ${path}`)
  }

  const getAPromise = tt.ensureTranslateConfig(true)
  assert.ok(typeof resolveGetA === 'function', 'GET A must be in flight')
  await tt.saveTranslateConfig({ mode: 'summarize', target_lang: 'en' })
  assert.equal(tt.useTranslateConfig().config.conn_version, cfgPutB.conn_version)
  assert.equal(tt.useTranslateConfig().config.mode, 'summarize')

  // Now resolve stale GET A late -> must NOT overwrite PUT B!
  resolveGetA(cfgStaleA)
  await getAPromise
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(tt.useTranslateConfig().config.conn_version, cfgPutB.conn_version, 'late GET A must not roll back conn_version')
  assert.equal(tt.useTranslateConfig().config.mode, 'summarize', 'late GET A must not roll back mode')
  assert.equal(tt.useTranslateConfig().config.target_lang, 'en', 'late GET A must not roll back target_lang')

  // 5d. Lazy refresh for already-open terminals after settings change:
  //     markTranslateConfigStale() fires NO immediate GET, and the next
  //     useThoughtTranslation call refreshes /api/me/translate BEFORE POSTing /api/translate/thoughts.
  const cfgC = {
    ...cfgPutB,
    mode: 'translate',
    target_lang: 'zh-CN',
    conn_version: 'org:4444444444444444',
  }
  const callLog = []
  globalThis.__testTranslateApi = (method, path) => {
    callLog.push(`${method} ${path}`)
    if (method === 'GET' && path === '/api/me/translate') {
      return Promise.resolve(cfgC)
    }
    if (method === 'POST' && path === '/api/translate/thoughts') {
      return Promise.resolve({
        target_lang: 'zh-CN',
        conn_version: cfgC.conn_version,
        results: [{ hash: 'h2', status: 'ok', text: '懒刷新后的译文C' }],
      })
    }
    throw new Error(`unexpected api ${method} ${path}`)
  }

  tt.markTranslateConfigStale()
  assert.deepEqual(callLog, [], 'markTranslateConfigStale must be lazy and issue zero immediate GETs')

  const lazyText = 'Testing lazy config refresh in an open terminal before translating the next thought.'
  effects.length = 0
  tt.useThoughtTranslation(lazyText, { active: true, priority: true })
  for (const fn of effects) fn()
  await new Promise((r) => setTimeout(r, 20))
  // First step fetched GET /api/me/translate without sending a premature POST under the stale config.
  assert.deepEqual(callLog, ['GET /api/me/translate'], 'must refresh config before enqueueing translation')
  assert.equal(tt.useTranslateConfig().config.conn_version, cfgC.conn_version)

  // Re-render after config refresh now enqueues the thought translation under cfgC.
  effects.length = 0
  tt.useThoughtTranslation(lazyText, { active: true, priority: true })
  for (const fn of effects) fn()
  await new Promise((r) => setTimeout(r, 20))
  assert.deepEqual(callLog, ['GET /api/me/translate', 'POST /api/translate/thoughts'])
  const stLazy = tt.useThoughtTranslation(lazyText, { active: true, priority: true })
  assert.equal(stLazy.status, 'done')
  assert.equal(stLazy.text, '懒刷新后的译文C')
}

// 6. Personal connection dialog helpers & UI contract:
//    - blank API key keeps saved key intact
//    - personal dialog uses scope="user" (no Ollama)
//    - no bottom Save/Test bar in Settings page; mode & target language save immediately
//    - zh-CN category label uses Chinese "对话模式"
{
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('settings.cat.chat'), '对话模式')

  const saveNoKey = logic.buildUserConnectionSavePatch({
    baseUrl: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    apiKey: '',
  })
  assert.deepEqual(saveNoKey, {
    aux_source: 'user',
    base_url: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
  })
  assert.equal('api_key' in saveNoKey, false, 'blank API key must not overwrite saved key')

  const saveWithKey = logic.buildUserConnectionSavePatch({
    baseUrl: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    apiKey: 'sk-new-personal',
  })
  assert.deepEqual(saveWithKey, {
    aux_source: 'user',
    base_url: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    api_key: 'sk-new-personal',
  })

  const cfg = {
    enabled: true,
    mode: 'summarize',
    target_lang: 'en',
    aux_source: 'user',
    active_source: 'user',
    active_model: 'deepseek-flash',
    org_aux: { configured: true, model: 'gpt-4o-mini', allow_user: true },
    base_url: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    has_key: true,
  }
  assert.equal(logic.hasPersonalConnectionConfigured(cfg), true)
  assert.equal(logic.hasPersonalConnectionConfigured({ ...cfg, base_url: '', model: '' }), false)

  const testPayload = logic.buildUserConnectionTestPayload(cfg, {
    baseUrl: 'https://openrouter.ai/api/v1',
    model: 'google/gemini-2.5-flash-lite',
    apiKey: '',
  })
  assert.deepEqual(testPayload, {
    aux_source: 'user',
    mode: 'summarize',
    target_lang: 'en',
    base_url: 'https://openrouter.ai/api/v1',
    model: 'google/gemini-2.5-flash-lite',
  })

  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  assert.ok(settingsSrc.includes('LlmConnectionDialog') && settingsSrc.includes('scope="user"'), 'Settings uses shared LlmConnectionDialog with user scope')
  assert.ok(!settingsSrc.includes('sm-card-foot'), 'removed bottom test/save footer bar from thinking translation card')
  assert.ok(settingsSrc.includes('updateImmediate({ mode: v })'), 'display mode saves immediately')
  assert.ok(settingsSrc.includes('updateImmediate({ target_lang: e.target.value })'), 'target language saves immediately')
}

console.log('translate settings: all tests passed')
