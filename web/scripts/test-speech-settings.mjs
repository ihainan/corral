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

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const speechLogicUrl = loadTs('../src/pages/speechSettingsLogic.ts', { '../i18n': i18nUrl })
const speechLogic = await import(speechLogicUrl)
const settingsNavUrl = loadTs('../src/pages/settingsNav.ts', { '../i18n': i18nUrl })
const settingsNav = await import(settingsNavUrl)
const providersUrl = loadTs('../src/lib/llmProviders.ts')
const providers = await import(providersUrl)

i18n.setLang('zh-CN')

// 1. Terms length limit (400 Unicode code points).
{
  assert.equal(speechLogic.SPEECH_TERMS_MAX_CHARS, 400)
  assert.equal(speechLogic.countSpeechTermsChars('  pnpm, useEffect  '), 15)

  const exact400 = '词'.repeat(400)
  const okRes = speechLogic.validateSpeechTerms(`  ${exact400}  `)
  assert.equal(okRes.ok, true)
  assert.equal(okRes.count, 400)
  assert.equal(okRes.value, exact400)

  const over401 = '词'.repeat(401)
  const errRes = speechLogic.validateSpeechTerms(over401)
  assert.equal(errRes.ok, false)
  assert.equal(errRes.count, 401)
  assert.ok(errRes.error.includes('400'))

  // Surrogate pairs count as 1 code point (matching Go utf8.RuneCountInString).
  const astral = '🚀'.repeat(400)
  assert.equal(speechLogic.validateSpeechTerms(astral).ok, true)
  assert.equal(speechLogic.validateSpeechTerms('🚀'.repeat(401)).ok, false)
}

// 2. Three UI states for personal SpeechSubpage: org_available, user_only, locked.
{
  const orgAvailableCfg = {
    source: '',
    active_source: 'org',
    active_model: 'qwen3-asr-flash',
    active_provider_id: 'bailian',
    active_provider_label: '阿里云百炼',
    base_url: '',
    model: '',
    has_key: false,
    language: 'auto',
    terms: '',
    max_seconds: 120,
    daily_quota_seconds: 3600,
    used_today_seconds: 300,
    org_speech: {
      configured: true,
      provider_id: 'bailian',
      provider_label: '阿里云百炼',
      model: 'qwen3-asr-flash',
      allow_user: true,
    },
  }
  assert.equal(speechLogic.initialSpeechSelectedSource(orgAvailableCfg), 'org')
  const uiOrg = speechLogic.resolveSpeechUiState(orgAvailableCfg, 'org')
  assert.equal(uiOrg.kind, 'org_available')
  assert.equal(uiOrg.showSourceSelector, true)
  assert.equal(uiOrg.showOrgModelRow, true)
  assert.equal(uiOrg.showPersonalForm, false)
  assert.ok(uiOrg.activeLabel.includes('qwen3-asr-flash'))

  const uiPickUser = speechLogic.resolveSpeechUiState(orgAvailableCfg, 'user')
  assert.equal(uiPickUser.showSourceSelector, true)
  assert.equal(uiPickUser.showPersonalForm, true)
  assert.equal(uiPickUser.showOrgModelRow, false)

  // Locked by admin
  const lockedCfg = {
    ...orgAvailableCfg,
    org_speech: { ...orgAvailableCfg.org_speech, allow_user: false },
  }
  const uiLocked = speechLogic.resolveSpeechUiState(lockedCfg, 'user')
  assert.equal(uiLocked.kind, 'locked')
  assert.equal(uiLocked.locked, true)
  assert.equal(uiLocked.showSourceSelector, false)
  assert.equal(uiLocked.showPersonalForm, false)
  assert.equal(uiLocked.showOrgModelRow, true)
  assert.equal(uiLocked.showLockedUnconfigured, false)

  // Locked & unconfigured
  const lockedUnconf = {
    ...lockedCfg,
    active_source: 'none',
    active_model: '',
    org_speech: { configured: false, provider_id: '', provider_label: '', model: '', allow_user: false },
  }
  const uiLockedUnconf = speechLogic.resolveSpeechUiState(lockedUnconf, 'org')
  assert.equal(uiLockedUnconf.showLockedUnconfigured, true)
  assert.equal(uiLockedUnconf.badgeTone, 'warn')

  // Org unconfigured, user allowed
  const userOnlyCfg = {
    ...orgAvailableCfg,
    active_source: 'none',
    active_model: '',
    org_speech: { configured: false, provider_id: '', provider_label: '', model: '', allow_user: true },
  }
  assert.equal(speechLogic.initialSpeechSelectedSource(userOnlyCfg), 'user')
  const uiUserOnly = speechLogic.resolveSpeechUiState(userOnlyCfg, 'user')
  assert.equal(uiUserOnly.kind, 'user_only')
  assert.equal(uiUserOnly.showSourceSelector, false)
  assert.equal(uiUserOnly.showPersonalForm, true)
  assert.equal(uiUserOnly.showOrgUnconfiguredHint, true)
}

// 3. Quota formatting & personal connection save/test payloads.
{
  assert.equal(speechLogic.formatSpeechQuotaSummary(300, 3600), '今日已用 5 / 60 分钟')
  assert.equal(speechLogic.formatSpeechQuotaSummary(0, 0), '组织连接不限每日时长')

  assert.deepEqual(
    speechLogic.buildUserSpeechConnSavePayload({
      baseUrl: 'https://api.openai.com/v1',
      model: 'gpt-transcribe',
      apiKey: 'sk-user-123',
    }),
    {
      source: 'user',
      base_url: 'https://api.openai.com/v1',
      model: 'gpt-transcribe',
      api_key: 'sk-user-123',
    },
  )
  assert.deepEqual(
    speechLogic.buildUserSpeechConnSavePayload({
      baseUrl: 'https://api.openai.com/v1',
      model: 'gpt-transcribe',
      apiKey: '',
      clearKey: true,
    }),
    {
      source: 'user',
      base_url: 'https://api.openai.com/v1',
      model: 'gpt-transcribe',
      clear_key: true,
    },
  )
  assert.deepEqual(
    speechLogic.buildUserSpeechConnTestPayload({
      baseUrl: 'https://api.groq.com/openai/v1',
      model: 'whisper-large-v3-turbo',
      apiKey: 'gsk-123',
    }),
    {
      base_url: 'https://api.groq.com/openai/v1',
      model: 'whisper-large-v3-turbo',
      api_key: 'gsk-123',
    },
  )
}

// 4. Settings navigation & source wiring: /settings/chat/speech and shared dialog presets.
{
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/chat/speech'), { cat: 'chat', sub: 'speech' })
  assert.equal(settingsNav.buildSettingsPath('chat', 'speech'), '/settings/chat/speech')

  const resZh = settingsNav.filterSettingsNav({ query: '常用术语', isAdmin: false, hasRecordings: false })
  assert.ok(resZh.items.some((it) => it.cat === 'chat' && it.sub === 'speech' && it.id === 'speechTerms'))

  i18n.setLang('en')
  const resEn = settingsNav.filterSettingsNav({ query: 'dictation', isAdmin: false, hasRecordings: false })
  assert.ok(resEn.items.some((it) => it.cat === 'chat' && it.sub === 'speech'))

  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  const dlgSrc = readFileSync(fileURLToPath(new URL('../src/components/LlmConnectionDialog.tsx', import.meta.url)), 'utf8')
  assert.ok(settingsSrc.includes('presets={SPEECH_PROVIDER_PRESETS}'), 'SpeechSubpage reuses LlmConnectionDialog with SPEECH_PROVIDER_PRESETS')
  assert.ok(settingsSrc.includes("onOpenSub('speech')"), 'Chat settings opens speech subpage')
  assert.ok(dlgSrc.includes('presets = LLM_PROVIDER_PRESETS'), 'LlmConnectionDialog accepts custom presets list')
  assert.equal(providers.llmProvidersForScope('user', providers.SPEECH_PROVIDER_PRESETS).length, 5, 'all 5 speech providers available for users')

  // 5. Concurrent save conflict (HTTP 409 settings_conflict) localized error text.
  const apiUrl = loadTs('../src/api.ts', { './i18n': i18nUrl })
  const apiMod = await import(apiUrl)
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('error.settings_conflict'), '设置已被修改，请重新打开')
  assert.equal(
    apiMod.errorText(new apiMod.ApiError(409, 'settings_conflict', '设置已被修改，请重新打开')),
    '设置已被修改，请重新打开',
  )
  i18n.setLang('en')
  assert.ok(apiMod.errorText(new apiMod.ApiError(409, 'settings_conflict', '')).length > 0)
}

console.log('speech settings: all tests passed')
