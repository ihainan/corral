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
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const storageMap = new Map()
globalThis.localStorage = {
  getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
  setItem: (k, v) => {
    storageMap.set(k, String(v))
  },
  removeItem: (k) => {
    storageMap.delete(k)
  },
}
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const pageTextUrl = loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl })
const adminLogicUrl = loadTs('../src/pages/adminSettingsLogic.ts', {
  '../i18n': i18nUrl,
  './pageText': pageTextUrl,
})
const adminLogic = await import(adminLogicUrl)

// 1. i18n keys for L3 quotas & L6 privacy disclosures exist in both zh-CN and en without emoji/exclamation.
{
  const keys = [
    'convo.translate.quotaExceeded',
    'convo.translate.rateLimited',
    'convo.translate.defaultNoticeHost',
    'convo.translate.defaultNoticeGeneric',
    'convo.translate.defaultNoticeDismiss',
    'settings.translateDataDisclosureHost',
    'settings.translateDataDisclosureGeneric',
    'error.translate_quota_exceeded',
    'error.translate_rate_limited',
    'error.translate_text_too_long',
    'admin.sysSettings.item.aux_llm_rate_limit_rpm.label',
    'admin.sysSettings.item.aux_llm_rate_limit_rpm.desc',
    'admin.sysSettings.item.aux_llm_daily_chars.label',
    'admin.sysSettings.item.aux_llm_daily_chars.desc',
    'admin.sysSettings.unit.rpm',
    'admin.sysSettings.unit.chars',
    'admin.sysSettings.unitVal.rpm',
    'admin.sysSettings.unitVal.chars',
    'admin.sysSettings.range.rpm',
    'admin.sysSettings.range.chars',
  ]
  for (const lang of ['zh-CN', 'en']) {
    i18n.setLang(lang)
    for (const k of keys) {
      assert.ok(i18n.hasKey(k), `missing ${lang} key ${k}`)
      const v = i18n.t(k, { host: 'api.example.com', n: 30, min: 0, max: 600 })
      assert.ok(v.length > 0 && v !== k, `untranslated ${lang} key ${k}`)
      assert.ok(!v.includes('!') && !v.includes('！'), `${lang} key ${k} must not contain exclamation marks: ${v}`)
    }
  }
  i18n.setLang('zh-CN')
}

// 2. Admin system settings presets, value formatting, and range formatting for new aux_llm quota settings.
{
  const rpmItem = {
    key: 'aux_llm_rate_limit_rpm',
    group: 'aux_llm',
    type: 'int',
    unit: 'rpm',
    min: 0,
    max: 600,
    value: 30,
    default_value: 30,
    source: 'default',
    locked: false,
  }
  const charsItem = {
    key: 'aux_llm_daily_chars',
    group: 'aux_llm',
    type: 'int',
    unit: 'chars',
    min: 0,
    max: 50000000,
    value: 500000,
    default_value: 500000,
    source: 'default',
    locked: false,
  }
  assert.ok(Array.isArray(adminLogic.SETTING_PRESETS.aux_llm_rate_limit_rpm))
  assert.ok(adminLogic.SETTING_PRESETS.aux_llm_rate_limit_rpm.includes(0))
  assert.ok(Array.isArray(adminLogic.SETTING_PRESETS.aux_llm_daily_chars))
  assert.ok(adminLogic.SETTING_PRESETS.aux_llm_daily_chars.includes(0))

  i18n.setLang('zh-CN')
  assert.equal(adminLogic.formatPresetChipLabel(rpmItem, 0), '不限')
  assert.equal(adminLogic.formatPresetChipLabel(rpmItem, 30), '30 次/分')
  assert.equal(adminLogic.formatPresetChipLabel(charsItem, 0), '不限')
  assert.equal(adminLogic.formatPresetChipLabel(charsItem, 500000), '500000 字符')
  assert.equal(adminLogic.formatSettingValue(rpmItem, 0), '不限')
  assert.equal(adminLogic.formatSettingValue(charsItem, 0), '不限')
  assert.ok(adminLogic.formatSettingRange(rpmItem).includes('600'))
  assert.ok(adminLogic.formatSettingRange(charsItem).includes('50000000'))

  i18n.setLang('en')
  assert.equal(adminLogic.formatPresetChipLabel(rpmItem, 0), 'Unlimited')
  assert.equal(adminLogic.formatPresetChipLabel(rpmItem, 30), '30 req/min')
  assert.equal(adminLogic.formatPresetChipLabel(charsItem, 500000), '500000 chars')
  i18n.setLang('zh-CN')
}

// 3. thoughtTranslate helpers: translateDisclosureHost & dismissDefaultTranslateNotice.
{
  const reactStub = `data:text/javascript;base64,${Buffer.from(
    'export function useEffect() {} export function useSyncExternalStore() { return 0 }',
  ).toString('base64')}`
  const apiStub = `data:text/javascript;base64,${Buffer.from(
    'export class ApiError extends Error { constructor(status, code, msg) { super(msg); this.status = status; this.code = code } }\nexport async function api() { return {} }\nexport function onAuthChange() {}',
  ).toString('base64')}`
  const trUrl = loadTs('../src/terminal/thoughtTranslate.ts', {
    react: reactStub,
    '../api': apiStub,
  })
  const tr = await import(trUrl)

  const orgCfg = {
    enabled: true,
    default_enabled: true,
    mode: 'translate',
    target_lang: 'zh-CN',
    aux_source: '',
    active_source: 'org',
    active_model: 'qwen-flash',
    active_host: 'llm.corp.example',
    org_aux: { configured: true, model: 'qwen-flash', host: 'llm.corp.example', allow_user: true },
    base_url: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    has_key: true,
  }
  assert.equal(tr.translateDisclosureHost(orgCfg, 'org'), 'llm.corp.example')
  assert.equal(tr.translateDisclosureHost(orgCfg, 'user'), 'api.deepseek.com')
  assert.equal(tr.extractHostFromUrl('https://openrouter.ai/api/v1'), 'openrouter.ai')
  assert.equal(tr.extractHostFromUrl('not-a-url'), '')
  assert.equal(tr.MAX_THOUGHT_CHARS, 8000)

  tr.dismissDefaultTranslateNotice()
  assert.equal(storageMap.get('corral.thought_translate_default_notice_dismissed'), '1')
}

// 4. Verify Settings.tsx and Conversation.tsx wire the L6 disclosure and L3 quota error labels.
{
  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  assert.ok(settingsSrc.includes('data-translate-disclosure=""'), 'Settings.tsx must render translation data disclosure')
  assert.ok(settingsSrc.includes('settings.translateDataDisclosureHost'), 'Settings.tsx must use host disclosure copy')

  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  assert.ok(convoSrc.includes('data-translate-default-notice=""'), 'Conversation.tsx must render one-time default notice')
  assert.ok(convoSrc.includes('translate_quota_exceeded'), 'Conversation.tsx must map translate_quota_exceeded error code')
  assert.ok(convoSrc.includes('convo.translate.quotaExceeded'), 'Conversation.tsx must show localized quota exceeded message')
}

console.log('secdata translate & quota tests: OK')
