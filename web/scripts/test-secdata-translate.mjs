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
const mockLS = {
  get length() {
    return storageMap.size
  },
  key: (i) => [...storageMap.keys()][i] ?? null,
  getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
  setItem: (k, v) => {
    storageMap.set(k, String(v))
  },
  removeItem: (k) => {
    storageMap.delete(k)
  },
}
globalThis.localStorage = mockLS
globalThis.window = {
  localStorage: mockLS,
  sessionStorage: mockLS,
  addEventListener() {},
  removeEventListener() {},
  dispatchEvent() {},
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
    'convo.translate.consentModelHost',
    'convo.translate.consentModel',
    'convo.translate.consentHost',
    'convo.translate.consentGeneric',
    'convo.translate.consentStart',
    'convo.translate.consentDecline',
    'convo.translate.consentRemember',
    'settings.translateDataDisclosureHost',
    'settings.translateDataDisclosureGeneric',
    'error.translate_quota_exceeded',
    'error.translate_rate_limited',
    'error.translate_text_too_long',
    'error.translate_consent_required',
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
      const v = i18n.t(k, { host: 'api.example.com', model: 'qwen-flash', n: 30, min: 0, max: 600 })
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

// 3. thoughtTranslate helpers: translateDisclosureHost, F1 pre-send consent gate, and F2 per-user notice isolation.
{
  const effects = []
  const authListeners = []
  let apiCalls = []
  let apiHandler = async () => ({})
  globalThis.__secdataTestEffects = effects
  globalThis.__secdataAuthListeners = authListeners
  globalThis.__secdataApi = (method, path, body) => {
    apiCalls.push({ method, path, body })
    return apiHandler(method, path, body)
  }
  const reactStub = `data:text/javascript;base64,${Buffer.from(
    'export function useEffect(fn) { globalThis.__secdataTestEffects.push(fn) } export function useSyncExternalStore(_sub, snap) { return snap() }',
  ).toString('base64')}`
  const apiStub = `data:text/javascript;base64,${Buffer.from(
    'export class ApiError extends Error { constructor(status, code, msg) { super(msg); this.status = status; this.code = code } }\nexport function api(m, p, b) { return globalThis.__secdataApi(m, p, b) }\nexport function onAuthChange(fn) { globalThis.__secdataAuthListeners.push(fn); return () => {} }',
  ).toString('base64')}`
  const storageUrl = loadTs('../src/storage.ts')
  const storageMod = await import(storageUrl)
  const trUrl = loadTs('../src/terminal/thoughtTranslate.ts', {
    react: reactStub,
    '../api': apiStub,
    '../storage': storageUrl,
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

  // F2: dismissDefaultTranslateNotice writes per-user key, clears on logout, resets on auth switch.
  storageMap.clear()
  storageMod.setStorageUser(101)
  tr.resetDefaultTranslateNoticeForTest()
  assert.equal(tr.isDefaultTranslateNoticeDismissed(), false)
  tr.dismissDefaultTranslateNotice()
  assert.equal(storageMap.get('corral.u.101.thought_translate_default_notice_dismissed'), '1')
  assert.equal(storageMap.get('corral.thought_translate_default_notice_dismissed'), undefined, 'must not write shared unscoped key when signed in')
  assert.equal(tr.isDefaultTranslateNoticeDismissed(), true)

  // Auth switch to user 202 must reset in-memory flag and never inherit user 101 dismissal.
  for (const fn of authListeners) fn()
  storageMod.setStorageUser(202)
  assert.equal(tr.isDefaultTranslateNoticeDismissed(), false, 'user 202 must not inherit user 101 dismissed notice')

  // Logout cleanup for user 101 clears both scoped key and any legacy unscoped key.
  storageMap.set('corral.thought_translate_default_notice_dismissed', '1')
  await storageMod.clearUserStorage(101)
  assert.equal(storageMap.get('corral.u.101.thought_translate_default_notice_dismissed'), undefined)
  assert.equal(storageMap.get('corral.thought_translate_default_notice_dismissed'), undefined)

  // F1: When org default is ON and user has never saved preferences (default_enabled=true),
  // opening a session with thinking text MUST NOT send POST /api/translate/thoughts until user clicks Start.
  storageMod.setStorageUser(303)
  for (const fn of authListeners) fn()
  apiCalls = []
  apiHandler = async (method, path, body) => {
    if (method === 'GET' && path === '/api/me/translate') return orgCfg
    if (method === 'PUT' && path === '/api/me/translate') {
      return { ...orgCfg, enabled: body.enabled, default_enabled: false }
    }
    if (method === 'POST' && path === '/api/translate/thoughts') {
      return {
        target_lang: 'zh-CN',
        results: [{ hash: 'h1', status: 'ok', text: '译文：已确认' }],
      }
    }
    return {}
  }
  await tr.ensureTranslateConfig(true)
  const sampleThought = 'Checking the cache lookup before sending any reasoning text to the model.'
  effects.length = 0
  const st1 = tr.useThoughtTranslation(sampleThought, { active: true, priority: false })
  for (const fn of effects) fn()
  assert.equal(st1.status, 'consent')
  const st2 = tr.useThoughtTranslation(sampleThought, { active: true, priority: false })
  assert.equal(st2.status, 'consent')
  assert.equal(st2.needsDefaultConsent, true)
  assert.equal(st2.consentModel, 'qwen-flash')
  assert.equal(st2.disclosureHost, 'llm.corp.example')
  assert.equal(
    apiCalls.filter((c) => c.path === '/api/translate/thoughts').length,
    0,
    'must not issue /api/translate/thoughts before user explicitly chooses Start',
  )

  // Clicking "Start translating" (one-session, remember=false) approves in-memory and sends confirm_default: true.
  await tr.approveDefaultTranslate({ remember: false })
  effects.length = 0
  tr.useThoughtTranslation(sampleThought, { active: true, priority: true })
  for (const fn of effects) fn()
  await new Promise((r) => setTimeout(r, 20))
  const sentCalls = apiCalls.filter((c) => c.path === '/api/translate/thoughts')
  assert.equal(sentCalls.length, 1, 'should send translation request after user clicks Start')
  assert.equal(sentCalls[0].body.confirm_default, true, 'one-session default opt-in must pass confirm_default: true')
  assert.equal(apiCalls.filter((c) => c.method === 'PUT' && c.path === '/api/me/translate').length, 0)

  // Auth change resets one-session consent back to requiring consent.
  for (const fn of authListeners) fn()
  apiCalls = []
  await tr.ensureTranslateConfig(true)
  assert.equal(tr.needsDefaultTranslateConsent(orgCfg), true, 'auth change must reset one-session consent')

  // Clicking "No thanks" persists personal enabled: false and never sends translation requests.
  await tr.declineDefaultTranslate()
  const putCalls = apiCalls.filter((c) => c.method === 'PUT' && c.path === '/api/me/translate')
  assert.equal(putCalls.length, 1)
  assert.equal(putCalls[0].body.enabled, false)
  effects.length = 0
  const stOff = tr.useThoughtTranslation(sampleThought, { active: true, priority: true })
  for (const fn of effects) fn()
  assert.equal(stOff.enabled, false)
  assert.equal(apiCalls.filter((c) => c.path === '/api/translate/thoughts').length, 0)

  // Clicking "Start translating" with "Don't ask again" (remember=true) saves enabled: true (default_enabled becomes false),
  // and subsequent requests succeed without needing confirm_default.
  for (const fn of authListeners) fn()
  apiCalls = []
  await tr.ensureTranslateConfig(true)
  await tr.approveDefaultTranslate({ remember: true })
  const saveOn = apiCalls.filter((c) => c.method === 'PUT' && c.path === '/api/me/translate')
  assert.equal(saveOn.length, 1)
  assert.equal(saveOn[0].body.enabled, true)
  effects.length = 0
  tr.useThoughtTranslation(sampleThought, { active: true, priority: true })
  for (const fn of effects) fn()
  await new Promise((r) => setTimeout(r, 20))
  const savedSent = apiCalls.filter((c) => c.path === '/api/translate/thoughts')
  assert.equal(savedSent.length, 1)
  assert.equal(savedSent[0].body.confirm_default, undefined, 'persisted personal opt-in does not need confirm_default')

  storageMod.setStorageUser(null)
}

// 4. Verify Settings.tsx and Conversation.tsx wire the L6 disclosure and L3 quota error labels.
{
  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  assert.ok(settingsSrc.includes('data-translate-disclosure=""'), 'Settings.tsx must render translation data disclosure')
  assert.ok(settingsSrc.includes('settings.translateDataDisclosureHost'), 'Settings.tsx must use host disclosure copy')

  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  assert.ok(convoSrc.includes('data-translate-default-notice=""'), 'Conversation.tsx must render default notice/consent container')
  assert.ok(convoSrc.includes('data-translate-consent=""'), 'Conversation.tsx must render pre-send consent prompt')
  assert.ok(convoSrc.includes('approveDefaultTranslate'), 'Conversation.tsx must wire Start translating action')
  assert.ok(convoSrc.includes('declineDefaultTranslate'), 'Conversation.tsx must wire No thanks action')
  assert.ok(convoSrc.includes('translate_quota_exceeded'), 'Conversation.tsx must map translate_quota_exceeded error code')
  assert.ok(convoSrc.includes('convo.translate.quotaExceeded'), 'Conversation.tsx must show localized quota exceeded message')
}

console.log('secdata translate & quota tests: OK')
