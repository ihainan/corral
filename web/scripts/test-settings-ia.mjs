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

// 1. Category reorganization: 7 personal categories with expected zh-CN labels.
{
  i18n.setLang('zh-CN')
  assert.deepEqual(
    settingsNav.SETTINGS_CATS.map((c) => c.id),
    ['general', 'chat', 'notifications', 'terminal', 'touch', 'account', 'subscriptions'],
    '7 personal categories in expected order',
  )
  assert.deepEqual(
    settingsNav.SETTINGS_CATS.map((c) => i18n.t(c.labelKey)),
    ['通用与外观', '对话', '通知与声音', '终端', '触控与键栏', '账户与安全', '订阅用量'],
    'zh-CN category labels match Phase 2A IA',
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
  assert.equal(settingsNav.buildSettingsPath('touch', 'advanced'), '/settings/touch')

  // SPA linkPolicy recognizes settings category & subpage routes.
  assert.equal(linkPolicy.isAppRoutePath('/settings'), true)
  assert.equal(linkPolicy.isAppRoutePath('/settings/notifications'), true)
  assert.equal(linkPolicy.isAppRoutePath('/settings/notifications/webhook'), true)
}

// 3. Search locates items inside subpages (zh-CN and en) and respects touch desktopOnly filtering.
{
  i18n.setLang('zh-CN')

  const gpuRes = settingsNav.filterSettingsNav({ query: 'GPU', isAdmin: false, hasRecordings: false })
  assert.ok(gpuRes.items.some((it) => it.cat === 'terminal' && it.sub === 'advanced' && it.id === 'webgl'), 'GPU search locates terminal/advanced webgl item')
  assert.ok(gpuRes.cats.some((c) => c.id === 'terminal'), 'GPU search includes terminal category')

  const barkRes = settingsNav.filterSettingsNav({ query: 'Bark', isAdmin: false, hasRecordings: false })
  assert.ok(barkRes.items.some((it) => it.cat === 'notifications' && it.sub === 'webhook' && it.id === 'webhook'), 'Bark search locates notifications/webhook')

  const sidebarRes = settingsNav.filterSettingsNav({ query: '置顶', isAdmin: false, hasRecordings: false })
  assert.ok(sidebarRes.items.some((it) => it.cat === 'chat' && it.sub === 'sidebar' && it.id === 'pinnedAgents'), '置顶 search locates chat/sidebar')

  const helperRes = settingsNav.filterSettingsNav({ query: '辅助进程', isAdmin: false, hasRecordings: false })
  assert.ok(helperRes.items.some((it) => it.cat === 'notifications' && it.sub === 'advanced' && it.id === 'corraldHints'), '辅助进程 search locates notifications/advanced')

  const noticesRes = settingsNav.filterSettingsNav({ query: '第三方声明', isAdmin: false, hasRecordings: false })
  assert.ok(noticesRes.items.some((it) => it.cat === 'general' && it.sub === 'about' && it.id === 'notices'), '第三方声明 search locates general/about')

  // Desktop vs touch filtering for desktopOnly items (shortcuts, keysFirst, composerEnter, optionIsMeta).
  const scDesktop = settingsNav.filterSettingsNav({ query: '快捷键', isAdmin: false, hasRecordings: false, coarse: false })
  assert.ok(scDesktop.items.some((it) => it.cat === 'general' && it.sub === 'shortcuts'), 'desktop search finds general/shortcuts')
  const scTouch = settingsNav.filterSettingsNav({ query: '快捷键', isAdmin: false, hasRecordings: false, coarse: true })
  assert.equal(scTouch.items.some((it) => it.sub === 'shortcuts'), false, 'touch search omits desktopOnly shortcuts subpage')

  i18n.setLang('en')
  const enWebhook = settingsNav.filterSettingsNav({ query: 'webhook', isAdmin: false, hasRecordings: false })
  assert.ok(enWebhook.items.some((it) => it.cat === 'notifications' && it.sub === 'webhook'), 'en search finds notifications/webhook')
  const enClipboard = settingsNav.filterSettingsNav({ query: 'clipboard', isAdmin: false, hasRecordings: false })
  assert.ok(enClipboard.items.some((it) => it.cat === 'terminal' && it.sub === 'advanced' && it.id === 'remoteClipboard'), 'en search finds terminal/advanced clipboard')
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

// 6. Webhook prefix matching and Bark preset availability.
{
  assert.equal(presets.matchesWebhookPrefix('https://api.day.app/abc123', 'https://api.day.app/'), true)
  assert.equal(presets.matchesWebhookPrefix('https://api.day.app/abc123', 'https://api.day.app'), true)
  assert.equal(presets.matchesWebhookPrefix('https://api.day.app.evil.com/abc', 'https://api.day.app/'), false)
  assert.equal(presets.matchesWebhookPrefix('http://api.day.app/abc', 'https://api.day.app/'), false)
  assert.equal(presets.matchesWebhookPrefix('https://hooks.example.com/team/abc', 'https://hooks.example.com/team/'), true)
  assert.equal(presets.matchesWebhookPrefix('https://hooks.example.com/teammate/abc', 'https://hooks.example.com/team/'), false)

  assert.equal(presets.isBarkWebhookAllowed([]), false, 'empty prefixes disables Bark preset')
  assert.equal(presets.isBarkWebhookAllowed(['https://hooks.example.com/team/']), false, 'non-Bark prefix disables Bark preset')
  assert.equal(presets.isBarkWebhookAllowed(['https://api.day.app']), true, 'Bark prefix without trailing slash enables Bark preset')
  assert.equal(presets.isBarkWebhookAllowed(['https://api.day.app/']), true, 'Bark prefix with trailing slash enables Bark preset')
  assert.equal(
    presets.isBarkWebhookAllowed(['https://hooks.example.com/team/', 'https://api.day.app/']),
    true,
    'Bark preset enabled when api.day.app is among allowed prefixes',
  )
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
  assert.ok(settingsSrc.includes('webhook-prefix-list') && settingsSrc.includes('isBarkWebhookAllowed'), 'Webhook subpage displays allowed prefixes and checks Bark availability')

  // CustomKeys dialog uses sheet modal, presets, and InfoTip syntax disclosure.
  assert.ok(customKeysSrc.includes('<Dialog') && customKeysSrc.includes('sheet') && customKeysSrc.includes('CUSTOM_KEY_PRESETS'), 'CustomKeys opens edit form in a sheet-capable Dialog with presets')
  assert.ok(customKeysSrc.includes('<InfoTip') && customKeysSrc.includes('customKeys.keysSyntaxInfo'), 'CustomKeys puts detailed syntax in InfoTip')

  // zh-CN copy cleanup.
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('settings.general.keysFirstCorral'), '应用优先')
  assert.equal(i18n.t('llm.conn.apiKey'), 'API 密钥')
  assert.equal(i18n.t('settings.translateBaseUrl'), '接口地址')
  assert.ok([...i18n.t('customKeys.keysHint')].length <= 45, 'customKeys.keysHint compressed to one concise line')
}

console.log('settings-ia: all tests passed')
