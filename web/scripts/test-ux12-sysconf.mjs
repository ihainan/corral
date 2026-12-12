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

function readSrc(relPath) {
  return readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
}

// Stub minimal browser globals for Node test execution.
let curPath = '/settings/sysconf/storage'
let curSearch = ''
const popListeners = []
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }
globalThis.location = {
  get pathname() {
    return curPath
  },
  get search() {
    return curSearch
  },
  origin: 'https://corral.example.com',
}
globalThis.history = {
  pushState(_s, _t, url) {
    const [p, q] = String(url).split('?')
    curPath = p
    curSearch = q ? '?' + q : ''
  },
  replaceState(_s, _t, url) {
    const [p, q] = String(url).split('?')
    curPath = p
    curSearch = q ? '?' + q : ''
  },
}
globalThis.window = {
  location: globalThis.location,
  addEventListener(ev, fn) {
    if (ev === 'popstate') popListeners.push(fn)
  },
  removeEventListener() {},
}

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const settingsNavUrl = loadTs('../src/pages/settingsNav.ts', { '../i18n': i18nUrl })
const settingsNav = await import(settingsNavUrl)
const pageTextUrl = loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl })
const pageText = await import(pageTextUrl)
const adminLogicUrl = loadTs('../src/pages/adminSettingsLogic.ts', {
  '../i18n': i18nUrl,
  './pageText': pageTextUrl,
})
const adminLogic = await import(adminLogicUrl)
const linkPolicyUrl = loadTs('../src/linkPolicy.ts')
const reactStub = `data:text/javascript;base64,${Buffer.from('export const useEffect = () => {}; export const useState = (v) => [v, () => {}];').toString('base64')}`
const routerUrl = loadTs('../src/router.ts', { react: reactStub, './linkPolicy': linkPolicyUrl })
const router = await import(routerUrl)
const apiUrl = loadTs('../src/api.ts', { './i18n': i18nUrl })
const apiMod = await import(apiUrl)

const settingsSrc = readSrc('../src/pages/Settings.tsx')
const adminSysSrc = readSrc('../src/pages/AdminSystemSettings.tsx')
const appSrc = readSrc('../src/app.tsx')
const portsSrc = readSrc('../src/terminal/PortsDialog.tsx')
const keysSrc = readSrc('../src/pages/Keys.tsx')
const recSrc = readSrc('../src/pages/Recordings.tsx')
const accessTierSrc = readSrc('../src/components/AccessTierBadge.tsx')

// ============================================================================
// Requirement 1: System Settings merged into Settings modal & page + search
// ============================================================================
{
  i18n.setLang('zh-CN')

  // sysconf is a category under admin group, NOT an external link
  assert.equal(settingsNav.SETTINGS_LINKS.some((l) => l.id === 'sysconf'), false, 'sysconf removed from SETTINGS_LINKS')
  const sysCat = settingsNav.SETTINGS_CATS.find((c) => c.id === 'sysconf')
  assert.ok(sysCat && sysCat.group === 'admin' && sysCat.requiresAdmin === true, 'sysconf is an admin-only category')

  // Parse & build paths for sysconf and all 6 subpages
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/sysconf'), { cat: 'sysconf', sub: null })
  for (const sub of ['aux_llm', 'speech', 'storage', 'sessions', 'security', 'features']) {
    assert.deepEqual(settingsNav.parseSettingsPath(`/settings/sysconf/${sub}`), { cat: 'sysconf', sub })
    assert.equal(settingsNav.buildSettingsPath('sysconf', sub), `/settings/sysconf/${sub}`)
  }

  // Legacy /admin/settings#hash parsing
  assert.equal(settingsNav.parseLegacyAdminSettingsHash('#security'), 'security')
  assert.equal(settingsNav.parseLegacyAdminSettingsHash('#features'), 'features')
  assert.equal(settingsNav.parseLegacyAdminSettingsHash('#sys-group-storage'), 'storage')
  assert.equal(settingsNav.parseLegacyAdminSettingsHash('#sys-section-aux_llm'), 'aux_llm')
  assert.equal(settingsNav.parseLegacyAdminSettingsHash('#unknown'), null)
  assert.equal(settingsNav.parseLegacyAdminSettingsHash(''), null)

  // Admin search finds system setting items (e.g. 录像保留天数, 强制两步验证)
  const recDaysZh = settingsNav.filterSettingsNav({ query: '录像保留天数', isAdmin: true, hasRecordings: false })
  assert.ok(
    recDaysZh.items.some((it) => it.cat === 'sysconf' && it.sub === 'storage' && it.id === 'recording_days'),
    'admin zh-CN search finds recording_days under sysconf/storage',
  )
  const totpZh = settingsNav.filterSettingsNav({ query: '强制两步验证', isAdmin: true, hasRecordings: false })
  assert.ok(
    totpZh.items.some((it) => it.cat === 'sysconf' && it.sub === 'security' && it.id === 'security_require_totp'),
    'admin zh-CN search finds security_require_totp under sysconf/security',
  )

  // Non-admin search MUST NOT see system settings items
  const recDaysMember = settingsNav.filterSettingsNav({ query: '录像保留天数', isAdmin: false, hasRecordings: false })
  assert.equal(recDaysMember.items.some((it) => it.cat === 'sysconf'), false, 'non-admin search hides recording_days')

  i18n.setLang('en')
  const recDaysEn = settingsNav.filterSettingsNav({ query: 'retention', isAdmin: true, hasRecordings: false })
  assert.ok(
    recDaysEn.items.some((it) => it.cat === 'sysconf' && it.sub === 'storage' && it.id === 'recording_days'),
    'admin en search finds recording_days under sysconf/storage',
  )

  // Group summary formatting (zh-CN & en)
  const sampleItems = [
    { key: 'aux_llm_base_url', group: 'aux_llm', type: 'string', value: 'https://api.example.com/v1', default_value: '', source: 'db', locked: false },
    { key: 'aux_llm_model', group: 'aux_llm', type: 'string', value: 'gpt-mini', default_value: '', source: 'db', locked: false },
    { key: 'speech_base_url', group: 'speech', type: 'string', value: 'https://dashscope.aliyuncs.com/compatible-mode/v1', default_value: '', source: 'db', locked: false },
    { key: 'speech_model', group: 'speech', type: 'string', value: 'paraformer', default_value: '', source: 'db', locked: false },
    { key: 'recording', group: 'storage', type: 'bool', value: true, default_value: false, source: 'db', locked: false },
    { key: 'recording_days', group: 'storage', type: 'int', unit: 'days', value: 30, default_value: 30, source: 'default', locked: false },
    { key: 'max_sessions_per_user', group: 'sessions', type: 'int', unit: 'sessions', value: 20, default_value: 20, source: 'default', locked: false },
    { key: 'code_server', group: 'features', type: 'bool', value: true, default_value: false, source: 'db', locked: false },
    { key: 'corrald_enabled', group: 'features', type: 'bool', value: true, default_value: true, source: 'default', locked: false },
  ]
  i18n.setLang('zh-CN')
  assert.equal(adminLogic.formatSystemGroupSummary({ group: 'aux_llm', items: sampleItems }), '已连接 · gpt-mini')
  assert.equal(adminLogic.formatSystemGroupSummary({ group: 'speech', items: sampleItems, speechProvider: '百炼' }), '百炼 · 已启用')
  assert.equal(adminLogic.formatSystemGroupSummary({ group: 'storage', items: sampleItems }), '录像保留 30 天')
  assert.equal(adminLogic.formatSystemGroupSummary({ group: 'sessions', items: sampleItems }), '单用户最多 20 会话')
  assert.equal(
    adminLogic.formatSystemGroupSummary({ group: 'security', items: sampleItems, securityPolicy: { require_totp: true, forbid_saved_password: false } }),
    '强制两步验证',
  )
  assert.equal(adminLogic.formatSystemGroupSummary({ group: 'features', items: sampleItems }), '网页编辑器 · 辅助进程')

  // Per-subpage dirty collection only tracks changes in the active group
  const draft = adminLogic.draftFromSettings(sampleItems)
  draft.recording_days = '90'
  draft.max_sessions_per_user = '50'
  const storageChanges = adminLogic.collectGroupSettingsChanges(sampleItems, 'storage', draft)
  assert.deepEqual(storageChanges.dirtyKeys, ['recording_days'])
  const sessionChanges = adminLogic.collectGroupSettingsChanges(sampleItems, 'sessions', draft)
  assert.deepEqual(sessionChanges.dirtyKeys, ['max_sessions_per_user'])

  // Source wiring: scope banner & legacy /admin/settings redirect
  assert.ok(adminSysSrc.includes('admin-sys-scope-banner') && adminSysSrc.includes("t('admin.sysSettings.scopeBanner')"))
  assert.ok(appSrc.includes("if (path === '/admin/settings') return <AdminSettingsRedirect />"))
  assert.ok(appSrc.includes("openSettingsModal('sysconf', sub)"))
  assert.ok(settingsSrc.includes("case 'sysconf':") && settingsSrc.includes('<AdminSystemSettingsContent'))
}

// ============================================================================
// D35: Port forward widening to all users requires confirmation
// ============================================================================
{
  assert.equal(pageText.needsPortShareConfirm('private', 'users'), true, 'private -> users needs confirmation')
  assert.equal(pageText.needsPortShareConfirm('users', 'private'), false, 'users -> private does not need confirmation')
  assert.equal(pageText.needsPortShareConfirm('users', 'users'), false, 'users -> users does not need confirmation')
  assert.equal(pageText.needsPortShareConfirm('private', 'private'), false, 'private -> private does not need confirmation')

  assert.ok(portsSrc.includes('needsPortShareConfirm'), 'PortsDialog checks needsPortShareConfirm')
  assert.ok(portsSrc.includes("t('ports.shareConfirmTitle'"), 'PortsDialog renders Confirm dialog with shareConfirmTitle')
  assert.ok(portsSrc.includes("t('ports.shareConfirmBody'"), 'PortsDialog explains who can access')

  i18n.setLang('zh-CN')
  assert.match(i18n.t('ports.shareConfirmBody', { port: 3000 }), /所有已登录用户/)
  i18n.setLang('en')
  assert.match(i18n.t('ports.shareConfirmBody', { port: 3000 }), /Anyone signed in/)
}

// ============================================================================
// D37: Deleting an in-use SSH key blocks with host list instead of failing Confirm
// ============================================================================
{
  i18n.setLang('zh-CN')
  const blockedRes = pageText.buildDeleteKeyConfirm({
    keyId: 7,
    keyName: 'ops-key',
    hosts: [{ id: 11, name: 'prod-1', auth: 'key', credential_id: 7 }],
    tr: (k, p) => i18n.t(k, p),
  })
  assert.equal(blockedRes.blocked, true)
  assert.equal(blockedRes.usedHosts.length, 1)
  assert.equal(blockedRes.title, '无法删除密钥「ops-key」')
  assert.equal(blockedRes.body.includes('无法登录'), false, 'copy must not falsely say host will fail to log in')

  i18n.setLang('en')
  const blockedEn = pageText.buildDeleteKeyConfirm({
    keyId: 7,
    keyName: 'ops-key',
    hosts: [{ id: 11, name: 'prod-1', auth: 'key', credential_id: 7 }],
    tr: (k, p) => i18n.t(k, p),
  })
  assert.equal(blockedEn.blocked, true)
  assert.equal(blockedEn.title, 'Cannot delete key “ops-key”')

  assert.ok(keysSrc.includes('if (msg.blocked)'), 'Keys.tsx branches on msg.blocked')
  assert.ok(keysSrc.includes('keys-blocked-list'), 'Keys.tsx renders in-use host list in non-destructive Dialog')
}

// ============================================================================
// S3: Settings search keeps active form mounted & preserves unsaved drafts
// ============================================================================
{
  assert.ok(settingsSrc.includes('const activeCat = cat'), 'SettingsWorkbench does not switch activeCat when searching')
  assert.ok(settingsSrc.includes('<div className="sm-content-wrap" hidden={searching}>'), 'SettingsCategoryContent stays mounted while searching')
  assert.ok(settingsSrc.includes('handleSelectExternalLink(e, href)'), 'SettingsSearchResults external links check dirty guard')
}

// ============================================================================
// S4: System settings discard confirmation & SPA navigation leave guard
// ============================================================================
{
  assert.ok(adminSysSrc.includes('onClick={() => setDiscardAsk(true)}'), 'Discard button opens confirmation dialog')
  assert.ok(adminSysSrc.includes("t('admin.sysSettings.discardConfirmTitleOne')") && adminSysSrc.includes("t('admin.sysSettings.discardConfirmTitle'"))
  assert.ok(adminSysSrc.includes('registerDraftCheck'), 'AdminSystemSettings registers beforeunload draft check')
  assert.ok(settingsSrc.includes('registerNavGuard'), 'Settings registers SPA navigation leave guard')

  // Test router.registerNavGuard directly
  let interceptedTo = null
  let savedProceed = null
  const unregister = router.registerNavGuard((to, proceed) => {
    interceptedTo = to
    savedProceed = proceed
    return true
  })

  curPath = '/settings/sysconf/storage'
  router.navigate('/hosts')
  assert.equal(curPath, '/settings/sysconf/storage', 'guarded navigate must not leave before confirmation')
  assert.equal(interceptedTo, '/hosts', 'guard received target route')
  assert.equal(typeof savedProceed, 'function', 'guard received proceed callback')

  // Calling proceed completes navigation
  savedProceed()
  assert.equal(curPath, '/hosts', 'proceed() navigates to target route')

  // replace=true (e.g. auth redirects) must NOT be blocked by nav guard
  interceptedTo = null
  router.navigate('/login', true)
  assert.equal(curPath, '/login', 'replace redirect bypasses nav guard')
  assert.equal(interceptedTo, null)
  unregister()
}

// ============================================================================
// S7: Password change warns about revoking personal access tokens (with count)
// ============================================================================
{
  assert.ok(settingsSrc.includes("api<PersonalAccessToken[]>('GET', '/api/me/tokens')"), 'PasswordDialog fetches active tokens')
  assert.ok(settingsSrc.includes('countActiveTokens(list)'), 'PasswordDialog counts active tokens')
  assert.ok(settingsSrc.includes("t('settings.passwordRevokeNoteCount'"), 'PasswordDialog shows active token count before submit')
  assert.ok(settingsSrc.includes("t(activeTokenCount === 0 ? 'settings.passwordChanged' : 'settings.passwordChangedWithTokens')"))

  i18n.setLang('zh-CN')
  assert.match(i18n.t('settings.passwordRevokeNoteCount', { n: 3 }), /3 个个人访问令牌/)
  i18n.setLang('en')
  assert.match(i18n.t('settings.passwordRevokeNoteCount', { n: 3 }), /3 active personal access tokens/)
}

// ============================================================================
// D36: Recording toggle mentions unencrypted disk storage & empty state has next step
// ============================================================================
{
  i18n.setLang('zh-CN')
  const descZh = i18n.t('admin.sysSettings.item.recording.desc')
  assert.match(descZh, /明文|未加密/)
  assert.match(descZh, /告知用户/)

  i18n.setLang('en')
  const descEn = i18n.t('admin.sysSettings.item.recording.desc')
  assert.match(descEn, /unencrypted/i)
  assert.match(descEn, /notify users/i)

  const emptyCount = (recSrc.match(/rec\.emptyOnBody/g) ?? []).length
  assert.equal(emptyCount, 2, 'Recordings.tsx renders empty-state guidance on both desktop and mobile views')
  assert.ok(recSrc.includes("openSettingsModal('sysconf', 'storage')"), 'Admin empty state links directly to System Settings -> Storage & recordings')
}

// ============================================================================
// S5: AccessTierBadge "Open Settings" jumps directly to Notifications -> Advanced
// ============================================================================
{
  assert.equal(accessTierSrc.includes("navigate('/settings')"), false, 'AccessTierBadge no longer navigates to bare /settings')
  assert.ok(
    accessTierSrc.includes("openSettingsModal('notifications', 'advanced', 'installHints')"),
    'AccessTierBadge opens Settings directly at notifications/advanced and focuses installHints',
  )
}

// ============================================================================
// S6: Display name maxLength + localized display_name_too_long error
// ============================================================================
{
  assert.ok(settingsSrc.includes('const DISPLAY_NAME_MAX = 64'), 'ProfileSetting defines 64-char limit')
  assert.ok(settingsSrc.includes('maxLength={DISPLAY_NAME_MAX}'), 'ProfileSetting input sets maxLength=64')

  i18n.setLang('zh-CN')
  const errZh = new apiMod.ApiError(400, 'display_name_too_long', 'display name is too long')
  assert.equal(errZh.human, '显示名称不能超过 64 个字符。')

  i18n.setLang('en')
  const errEn = new apiMod.ApiError(400, 'display_name_too_long', 'display name is too long')
  assert.equal(errEn.human, 'Display name must be 64 characters or fewer.')
}

console.log('test-ux12-sysconf: all checks passed')
