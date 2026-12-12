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

// Stub minimal browser globals for i18n.ts in Node.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const settingsNavUrl = loadTs('../src/pages/settingsNav.ts', { '../i18n': i18nUrl })
const settingsNav = await import(settingsNavUrl)
const presetsUrl = loadTs('../src/pages/settingsPresets.ts', { '../i18n': i18nUrl })
const presets = await import(presetsUrl)
const keysUrl = loadTs('../src/terminal/keys.ts')
const macroUrl = loadTs('../src/terminal/macro.ts', { './keys': keysUrl })
const macro = await import(macroUrl)
const linkPolicyUrl = loadTs('../src/linkPolicy.ts')
const linkPolicy = await import(linkPolicyUrl)

// 1. Category reorganization: 7 personal categories + admin sysconf category with expected zh-CN labels.
{
  i18n.setLang('zh-CN')
  assert.deepEqual(
    settingsNav.visibleSettingsCats({ isAdmin: false }).map((c) => c.id),
    ['general', 'chat', 'notifications', 'terminal', 'touch', 'account', 'subscriptions'],
    '7 personal categories in expected order for non-admin',
  )
  assert.deepEqual(
    settingsNav.visibleSettingsCats({ isAdmin: false }).map((c) => i18n.t(c.labelKey)),
    ['通用与外观', '对话', '通知与声音', '终端', '触控与键栏', '账户与安全', '订阅用量'],
    'zh-CN personal category labels match Phase 2A IA',
  )
  assert.deepEqual(
    settingsNav.visibleSettingsCats({ isAdmin: true }).map((c) => c.id),
    ['general', 'chat', 'notifications', 'terminal', 'touch', 'account', 'subscriptions', 'sysconf'],
    'admin sees sysconf category in addition to 7 personal categories',
  )
}

// 2. Category & 3-level subpage path parsing, building, and SPA link policy.
{
  assert.deepEqual(settingsNav.parseSettingsPath('/settings'), { cat: null, sub: null })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/general'), { cat: 'general', sub: null })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/general/shortcuts'), { cat: 'general', sub: 'shortcuts' })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/general/advanced'), { cat: 'general', sub: 'advanced' })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/general/about'), { cat: 'general', sub: 'about' })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/chat/sidebar'), { cat: 'chat', sub: 'sidebar' })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/chat/speech'), { cat: 'chat', sub: 'speech' })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/chat/translate'), { cat: 'chat', sub: 'translate' })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/notifications/advanced'), { cat: 'notifications', sub: 'advanced' })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/notifications/webhook'), { cat: 'notifications', sub: 'webhook' })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/terminal/advanced'), { cat: 'terminal', sub: 'advanced' })

  // Invalid category or invalid subpage falls back cleanly.
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/nonexistent'), { cat: null, sub: null })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/touch/advanced'), { cat: 'touch', sub: null })
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/chat/webhook'), { cat: 'chat', sub: null })

  // buildSettingsPath
  assert.equal(settingsNav.buildSettingsPath(null), '/settings')
  assert.equal(settingsNav.buildSettingsPath('notifications'), '/settings/notifications')
  assert.equal(settingsNav.buildSettingsPath('notifications', 'webhook'), '/settings/notifications/webhook')
  assert.equal(settingsNav.buildSettingsPath('chat', 'translate'), '/settings/chat/translate')
  assert.equal(settingsNav.buildSettingsPath('touch', 'advanced'), '/settings/touch')

  // SPA linkPolicy recognizes settings category & subpage routes.
  assert.equal(linkPolicy.isAppRoutePath('/settings'), true)
  assert.equal(linkPolicy.isAppRoutePath('/settings/notifications'), true)
  assert.equal(linkPolicy.isAppRoutePath('/settings/notifications/webhook'), true)
  assert.equal(linkPolicy.isAppRoutePath('/settings/chat/translate'), true)
}

// 3. Search locates items inside subpages (zh-CN and en) and matches actual rendering visibility.
{
  i18n.setLang('zh-CN')

  const gpuRes = settingsNav.filterSettingsNav({ query: 'GPU', isAdmin: false, hasRecordings: false })
  assert.ok(gpuRes.items.some((it) => it.cat === 'terminal' && it.sub === 'advanced' && it.id === 'webgl'), 'GPU search locates terminal/advanced webgl item')
  assert.ok(gpuRes.cats.some((c) => c.id === 'terminal'), 'GPU search includes terminal category')

  const barkRes = settingsNav.filterSettingsNav({ query: 'Bark', isAdmin: false, hasRecordings: false })
  assert.ok(barkRes.items.some((it) => it.cat === 'notifications' && it.sub === 'webhook' && it.id === 'webhook'), 'Bark search locates notifications/webhook')

  const sidebarRes = settingsNav.filterSettingsNav({ query: '置顶', isAdmin: false, hasRecordings: false })
  assert.ok(sidebarRes.items.some((it) => it.cat === 'chat' && it.sub === 'sidebar' && it.id === 'pinnedAgents'), '置顶 search locates chat/sidebar')

  const translateZhRes = settingsNav.filterSettingsNav({ query: '翻译', isAdmin: false, hasRecordings: false })
  assert.ok(translateZhRes.items.some((it) => it.cat === 'chat' && it.sub === 'translate' && it.id === 'translate'), '翻译 search locates chat/translate subpage')

  const helperRes = settingsNav.filterSettingsNav({ query: '辅助进程', isAdmin: false, hasRecordings: false })
  assert.ok(helperRes.items.some((it) => it.cat === 'notifications' && it.sub === 'advanced' && it.id === 'corraldHints'), '辅助进程 search locates notifications/advanced')

  const noticesRes = settingsNav.filterSettingsNav({ query: '第三方声明', isAdmin: false, hasRecordings: false })
  assert.ok(noticesRes.items.some((it) => it.cat === 'general' && it.sub === 'about' && it.id === 'notices'), '第三方声明 search locates general/about')

  // Keyboard settings (shortcuts, keysFirst, composerEnter) remain visible regardless of pointer type
  // so iPad + external keyboard users can still configure them.
  assert.equal(settingsNav.isSettingItemVisible('shortcuts', { isMac: true, oidcEnabled: false }), true)
  assert.equal(settingsNav.isSettingItemVisible('keysFirst', { isMac: false, oidcEnabled: false }), true)
  assert.equal(settingsNav.isSettingItemVisible('composerEnter', { isMac: false, oidcEnabled: false }), true)
  const scRes = settingsNav.filterSettingsNav({ query: '快捷键', isAdmin: false, hasRecordings: false, visibility: { isMac: true, oidcEnabled: false } })
  assert.ok(scRes.items.some((it) => it.cat === 'general' && it.sub === 'shortcuts'), 'search finds general/shortcuts')

  // Platform visibility: optionIsMeta only shown/searchable on Mac/iPad (isMac=true).
  const optMac = settingsNav.filterSettingsNav({ query: 'Option', isAdmin: false, hasRecordings: false, visibility: { isMac: true, oidcEnabled: false } })
  assert.ok(optMac.items.some((it) => it.id === 'optionIsMeta' && it.cat === 'terminal' && it.sub === 'advanced'), 'Mac/iPad search finds optionIsMeta')
  const optNonMac = settingsNav.filterSettingsNav({ query: 'Option', isAdmin: false, hasRecordings: false, visibility: { isMac: false, oidcEnabled: false } })
  assert.equal(optNonMac.items.some((it) => it.id === 'optionIsMeta'), false, 'Windows/Linux search hides optionIsMeta')
  assert.equal(optNonMac.cats.some((c) => c.id === 'terminal'), false, 'Windows/Linux Option search does not falsely match terminal category')

  // Server config visibility: SSO only shown/searchable when OIDC is enabled.
  const ssoOn = settingsNav.filterSettingsNav({ query: '单点登录', isAdmin: false, hasRecordings: false, visibility: { isMac: true, oidcEnabled: true } })
  assert.ok(ssoOn.items.some((it) => it.id === 'sso' && it.cat === 'account'), 'OIDC enabled search finds sso')
  const ssoOff = settingsNav.filterSettingsNav({ query: '单点登录', isAdmin: false, hasRecordings: false, visibility: { isMac: true, oidcEnabled: false } })
  assert.equal(ssoOff.items.some((it) => it.id === 'sso'), false, 'OIDC disabled search hides sso')
  assert.equal(ssoOff.cats.some((c) => c.id === 'account'), false, 'OIDC disabled search does not falsely match account category')

  // Dependent preference visibility: hidden sub-controls are omitted from search.
  const chimeToneOff = settingsNav.filterSettingsNav({ query: '音色', isAdmin: false, hasRecordings: false, visibility: { isMac: true, oidcEnabled: false, chimeOn: false } })
  assert.equal(chimeToneOff.items.some((it) => it.id === 'chimeTone'), false, 'chimeTone hidden when chime is off')
  const delayOff = settingsNav.filterSettingsNav({ query: '延迟', isAdmin: false, hasRecordings: false, visibility: { isMac: true, oidcEnabled: false, notifySubagentsOn: false } })
  assert.equal(delayOff.items.length, 0, 'notifySubagentDelay and sibling items do not match 延迟 when subagent notifications are off')
  const tapOff = settingsNav.filterSettingsNav({ query: '轻点', isAdmin: false, hasRecordings: false, visibility: { isMac: true, oidcEnabled: false, keybarOn: false } })
  assert.equal(tapOff.items.some((it) => it.id === 'tapKeyboard'), false, 'tapKeyboard hidden when keybar is off')
  const pushOff = settingsNav.filterSettingsNav({ query: '需要操作', isAdmin: false, hasRecordings: false, visibility: { isMac: true, oidcEnabled: false, pushEnabled: false } })
  assert.equal(pushOff.items.some((it) => it.id === 'notifyNeeds'), false, 'push preference rows hidden when server push is disabled')

  i18n.setLang('en')
  const enWebhook = settingsNav.filterSettingsNav({ query: 'webhook', isAdmin: false, hasRecordings: false })
  assert.ok(enWebhook.items.some((it) => it.cat === 'notifications' && it.sub === 'webhook'), 'en search finds notifications/webhook')
  const enClipboard = settingsNav.filterSettingsNav({ query: 'clipboard', isAdmin: false, hasRecordings: false })
  assert.ok(enClipboard.items.some((it) => it.cat === 'terminal' && it.sub === 'advanced' && it.id === 'remoteClipboard'), 'en search finds terminal/advanced clipboard')
  const enThinking = settingsNav.filterSettingsNav({ query: 'thinking', isAdmin: false, hasRecordings: false })
  assert.ok(enThinking.items.some((it) => it.cat === 'chat' && it.sub === 'translate' && it.id === 'translate'), 'en thinking search locates chat/translate subpage')
  const enTranslate = settingsNav.filterSettingsNav({ query: 'translate', isAdmin: false, hasRecordings: false })
  assert.ok(enTranslate.items.some((it) => it.cat === 'chat' && it.sub === 'translate' && it.id === 'translate'), 'en translate search locates chat/translate subpage')
  const enSsoOff = settingsNav.filterSettingsNav({ query: 'oidc', isAdmin: false, hasRecordings: false, visibility: { isMac: false, oidcEnabled: false } })
  assert.equal(enSsoOff.items.length, 0, 'en OIDC search returns nothing when OIDC is disabled')
}

// 4. Font size quick-select presets.
{
  assert.deepEqual([...presets.FONT_SIZE_PRESETS], [12, 13, 14, 16, 18], 'font size quick presets match spec')
}

// 5. Custom key presets: all 11 required macros exist, parse cleanly with parseMacro, and labels fit maxLabel=12.
{
  const requiredKeys = [
    'C-b c',
    'C-b d',
    'C-b n',
    'C-b p',
    'C-c',
    'Esc Esc',
    'S-Tab',
    '"/clear" Enter',
    '"git status" Enter',
    'C-r',
    'Up Enter',
  ]
  const actualKeys = presets.CUSTOM_KEY_PRESETS.map((p) => p.keys)
  for (const k of requiredKeys) {
    assert.ok(actualKeys.includes(k), `missing required custom key preset: ${k}`)
  }
  for (const p of presets.CUSTOM_KEY_PRESETS) {
    const parsed = macro.parseMacro(p.keys)
    assert.ok('steps' in parsed && parsed.steps.length > 0, `preset ${p.id} (${p.keys}) must parse cleanly`)
    for (const lang of ['zh-CN', 'en']) {
      i18n.setLang(lang)
      const label = i18n.t(p.labelKey)
      assert.ok(label.length > 0 && [...label].length <= 12, `preset ${p.id} ${lang} label "${label}" must be 1..12 chars`)
      assert.equal(macro.controlChars.test(label), false, `preset ${p.id} ${lang} label must not contain control chars`)
    }
  }
}

// 6. Webhook prefix matching (shared Go/frontend test table) and Bark preset resolution.
{
  const sharedCasesPath = fileURLToPath(new URL('../../internal/notify/testdata/webhook_prefix_cases.json', import.meta.url))
  const sharedCases = JSON.parse(readFileSync(sharedCasesPath, 'utf8'))
  assert.ok(Array.isArray(sharedCases) && sharedCases.length > 0, 'shared webhook prefix test table must not be empty')
  for (const tc of sharedCases) {
    const got = presets.matchesAnyWebhookPrefix(tc.url, tc.prefixes)
    assert.equal(got, tc.allowed, `shared webhook case "${tc.name}": url=${tc.url} prefixes=${JSON.stringify(tc.prefixes)}`)
  }

  // Bark preset resolution: whole-domain template vs exact device path vs explicit port mismatch.
  assert.deepEqual(presets.resolveBarkWebhookPreset([]), {
    available: false,
    mode: 'unavailable',
    fillUrl: null,
    matchedPrefix: null,
  })
  assert.deepEqual(presets.resolveBarkWebhookPreset(['https://hooks.example.com/team/']), {
    available: false,
    mode: 'unavailable',
    fillUrl: null,
    matchedPrefix: null,
  })
  assert.deepEqual(presets.resolveBarkWebhookPreset(['https://api.day.app:443/']), {
    available: false,
    mode: 'unavailable',
    fillUrl: null,
    matchedPrefix: null,
  })
  assert.deepEqual(presets.resolveBarkWebhookPreset(['https://api.day.app']), {
    available: true,
    mode: 'template',
    fillUrl: 'https://api.day.app/',
    matchedPrefix: 'https://api.day.app/',
  })
  assert.deepEqual(presets.resolveBarkWebhookPreset(['https://api.day.app/']), {
    available: true,
    mode: 'template',
    fillUrl: 'https://api.day.app/',
    matchedPrefix: 'https://api.day.app/',
  })
  // Bark preset resolution: NEVER auto-fills path/device key from admin prefix;
  // always fills ONLY the official server template https://api.day.app/.
  assert.deepEqual(presets.resolveBarkWebhookPreset(['https://api.day.app/my-real-device-key']), {
    available: true,
    mode: 'template',
    fillUrl: 'https://api.day.app/',
    matchedPrefix: 'https://api.day.app/',
  })
  assert.deepEqual(presets.resolveBarkWebhookPreset(['https://api.day.app/my-real-device-key/']), {
    available: true,
    mode: 'template',
    fillUrl: 'https://api.day.app/',
    matchedPrefix: 'https://api.day.app/',
  })
  assert.deepEqual(
    presets.resolveBarkWebhookPreset(['https://api.day.app/my-real-device-key/', 'https://api.day.app/']),
    {
      available: true,
      mode: 'template',
      fillUrl: 'https://api.day.app/',
      matchedPrefix: 'https://api.day.app/',
    },
    'Bark preset always returns official template without path credentials',
  )
  assert.equal(presets.isBarkWebhookAllowed(['https://api.day.app/my-real-device-key']), true)
  assert.equal(presets.isBarkWebhookAllowed(['https://api.day.app:443/']), false)
  assert.deepEqual(presets.resolveBarkWebhookPreset(['https://api.day.app/设备']), {
    available: true,
    mode: 'template',
    fillUrl: 'https://api.day.app/',
    matchedPrefix: 'https://api.day.app/',
  })
}

// 7. Source wiring checks: shared controls, mobile home category list, bottom admin links, CustomKeys dialog, zh-CN cleanup.
{
  const controlsSrc = readFileSync(fileURLToPath(new URL('../src/components/SettingsControls.tsx', import.meta.url)), 'utf8')
  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  const customKeysSrc = readFileSync(fileURLToPath(new URL('../src/pages/CustomKeys.tsx', import.meta.url)), 'utf8')

  for (const sym of ['export function Setting(', 'export function Switch(', 'export function Seg<', 'export function InfoTip(', 'export function SettingNavRow(']) {
    assert.ok(controlsSrc.includes(sym), `SettingsControls.tsx must export ${sym}`)
  }
  assert.ok(settingsSrc.includes("from '../components/SettingsControls'"), 'Settings.tsx imports shared Setting/Switch/Seg controls')
  assert.equal(settingsSrc.includes(' · Admin'), false, 'Settings.tsx must not contain hardcoded English " · Admin"')

  // Mobile home category list precedes bottom admin/more sections.
  const homeListIdx = settingsSrc.indexOf('data-settings-home-list=""')
  const bottomAdminIdx = settingsSrc.indexOf('pageSections.map((sec) =>')
  assert.ok(homeListIdx > 0 && bottomAdminIdx > homeListIdx, 'mobile home renders category list above bottom admin/more sections')
  assert.ok(settingsSrc.includes('FONT_SIZE_PRESETS.map('), 'Settings.tsx renders terminal font size quick presets')
  assert.ok(settingsSrc.includes('webhook-prefix-list') && settingsSrc.includes('resolveBarkWebhookPreset'), 'Webhook subpage displays allowed prefixes and resolves Bark preset')
  assert.ok(settingsSrc.includes("isSettingItemVisible('optionIsMeta', visibility)"), 'Settings.tsx renders optionIsMeta via shared visibility helper')
  assert.ok(settingsSrc.includes("isSettingItemVisible('sso', visibility)"), 'Settings.tsx renders sso via shared visibility helper')
  assert.equal(settingsSrc.includes('!coarse'), false, 'Settings.tsx does not hide keyboard settings behind !coarse')

  // CustomKeys dialog uses sheet modal, presets, and InfoTip syntax disclosure.
  assert.ok(customKeysSrc.includes('<Dialog') && customKeysSrc.includes('sheet') && customKeysSrc.includes('CUSTOM_KEY_PRESETS'), 'CustomKeys opens edit form in a sheet-capable Dialog with presets')
  assert.ok(customKeysSrc.includes('<InfoTip') && customKeysSrc.includes('customKeys.keysSyntaxInfo'), 'CustomKeys puts detailed syntax in InfoTip')

  // Chat home puts thinking translation behind a SettingNavRow entry and moves TranslateSettingsCard to sub === 'translate'.
  const chatHomeStart = settingsSrc.indexOf('function ChatHome(')
  const chatHomeEnd = settingsSrc.indexOf('interface SettingsContentProps')
  assert.ok(chatHomeStart > 0 && chatHomeEnd > chatHomeStart, 'Settings.tsx defines ChatHome')
  const chatHomeSrc = settingsSrc.slice(chatHomeStart, chatHomeEnd)
  assert.equal(chatHomeSrc.includes('TranslateSettingsCard'), false, 'ChatHome must not render TranslateSettingsCard inline')
  assert.equal(chatHomeSrc.includes('settings.translateEnable'), false, 'ChatHome must not render the thinking translation switch directly')
  assert.ok(chatHomeSrc.includes("t('settings.chat.inputDisplay')"), 'ChatHome uses the Input & Display group heading')
  assert.ok(
    chatHomeSrc.includes("label={t('settings.translate')}") &&
      chatHomeSrc.includes("hint={t('settings.sub.translateHint')}") &&
      chatHomeSrc.includes('itemId="translate"') &&
      chatHomeSrc.includes("onOpenSub('translate')") &&
      chatHomeSrc.includes('formatTranslateEntrySummary('),
    'ChatHome renders Thinking translation entry row with summary and data-setting-item="translate"',
  )
  assert.ok(
    settingsSrc.includes("if (sub === 'translate')") &&
      settingsSrc.includes('<TranslateSettingsCard onDirty={onTranslateDirty} />') &&
      settingsSrc.includes('data-settings-translate="" data-setting-item="translate"'),
    'chat translate subpage renders TranslateSettingsCard with data-setting-item="translate"',
  )

  // zh-CN copy cleanup.
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('settings.general.keysFirstCorral'), '应用优先')
  assert.equal(i18n.t('llm.conn.apiKey'), 'API 密钥')
  assert.equal(i18n.t('settings.translateBaseUrl'), '接口地址')
  assert.ok([...i18n.t('customKeys.keysHint')].length <= 45, 'customKeys.keysHint compressed to one concise line')
}

console.log('settings-ia: all tests passed')
