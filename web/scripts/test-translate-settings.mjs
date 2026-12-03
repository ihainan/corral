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

console.log('translate settings: all tests passed')
