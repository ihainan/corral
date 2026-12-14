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
let curHash = ''
let curState = null
const pushCalls = []
const replaceCalls = []
const popListeners = []
const hashListeners = []
function applyStubUrl(url) {
  const s = String(url)
  const [beforeHash, hashPart] = s.split('#')
  const [p, q] = beforeHash.split('?')
  curPath = p
  curSearch = q ? '?' + q : ''
  curHash = hashPart !== undefined ? '#' + hashPart : ''
}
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
  get hash() {
    return curHash
  },
  origin: 'https://corral.example.com',
}
globalThis.history = {
  get state() {
    return curState
  },
  pushState(s, _t, url) {
    curState = s
    pushCalls.push({ state: s, url: String(url) })
    applyStubUrl(url)
  },
  replaceState(s, _t, url) {
    curState = s
    replaceCalls.push({ state: s, url: String(url) })
    applyStubUrl(url)
  },
}
globalThis.window = {
  location: globalThis.location,
  addEventListener(ev, fn) {
    if (ev === 'popstate') popListeners.push(fn)
    if (ev === 'hashchange') hashListeners.push(fn)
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
const leaveGuardUrl = loadTs('../src/leaveGuard.ts')
const leaveGuard = await import(leaveGuardUrl)

const settingsSrc = readSrc('../src/pages/Settings.tsx')
const adminSysSrc = readSrc('../src/pages/AdminSystemSettings.tsx')
const adminSrc = readSrc('../src/pages/Admin.tsx')
const adminPhase2Src = readSrc('../src/pages/AdminPhase2.tsx')
const llmDlgSrc = readSrc('../src/components/LlmConnectionDialog.tsx')
const uiSrc = readSrc('../src/components/ui.tsx')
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
  assert.ok(appSrc.includes("openSettingsModal('sysconf', target.sub, target.focusItem)"))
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
// D37 + Review #9: Deleting an SSH key hints upfront without blocking DELETE;
// 409 in_use refreshes hosts if needed and opens host-linked dialog
// ============================================================================
{
  i18n.setLang('zh-CN')
  const hintRes = pageText.buildDeleteKeyConfirm({
    keyId: 7,
    keyName: 'ops-key',
    hosts: [{ id: 11, name: 'prod-1', auth: 'key', credential_id: 7 }],
    tr: (k, p) => i18n.t(k, p),
  })
  assert.equal(hintRes.usedHosts.length, 1)
  assert.equal(hintRes.title, '删除密钥「ops-key」？')
  assert.equal(hintRes.body.includes('无法登录'), false, 'copy must not falsely say host will fail to log in')

  i18n.setLang('en')
  const hintEn = pageText.buildDeleteKeyConfirm({
    keyId: 7,
    keyName: 'ops-key',
    hosts: [{ id: 11, name: 'prod-1', auth: 'key', credential_id: 7 }],
    tr: (k, p) => i18n.t(k, p),
  })
  assert.equal(hintEn.title, 'Delete key “ops-key”?')

  // snapshotMatchesInUseNames detects stale snapshots
  assert.equal(
    pageText.snapshotMatchesInUseNames(7, ['prod-1'], [{ id: 11, name: 'prod-1', auth: 'key', credential_id: 7 }]),
    true,
  )
  assert.equal(
    pageText.snapshotMatchesInUseNames(7, ['prod-1', 'prod-2'], [{ id: 11, name: 'prod-1', auth: 'key', credential_id: 7 }]),
    false,
    'missing newly-added host triggers refresh',
  )
  assert.equal(pageText.snapshotMatchesInUseNames(7, ['prod-1'], null), false, 'failed initial hosts fetch triggers refresh')

  // resolveInUseHosts maps linked hosts and preserves unlinked fallback names
  const resolved = pageText.resolveInUseHosts(
    7,
    ['prod-1', 'ghost-host'],
    [{ id: 11, name: 'prod-1', auth: 'key', credential_id: 7 }],
  )
  assert.deepEqual(
    resolved.linked.map((h) => h.id),
    [11],
  )
  assert.deepEqual(resolved.unlinkedNames, ['ghost-host'])

  assert.equal(keysSrc.includes('if (msg.blocked)'), false, 'Keys.tsx must not block DELETE based on stale frontend snapshot')
  assert.ok(keysSrc.includes("err.status === 409 && err.code === 'in_use'"), 'Keys.tsx handles 409 in_use from backend')
  assert.ok(keysSrc.includes('snapshotMatchesInUseNames'), 'Keys.tsx refreshes host list when snapshot does not match 409 hosts')
  assert.ok(keysSrc.includes('keys-blocked-list') && keysSrc.includes('KeyInUseDialog'), 'Keys.tsx renders host-linked KeyInUseDialog on 409 in_use')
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
// S6 + Review #10: Display name uses Unicode code-point validation, no HTML maxLength
// ============================================================================
{
  assert.equal(pageText.DISPLAY_NAME_MAX, 64)
  assert.equal(pageText.isDisplayNameTooLong('😀'.repeat(40)), false, '40 single-codepoint emojis (UTF-16 len 80) are allowed')
  assert.equal(pageText.isDisplayNameTooLong('😀'.repeat(64)), false, '64 single-codepoint emojis are allowed')
  assert.equal(pageText.isDisplayNameTooLong('😀'.repeat(65)), true, '65 single-codepoint emojis exceed 64 code points')
  assert.equal(pageText.isDisplayNameTooLong('   ' + 'a'.repeat(64) + '   '), false, 'surrounding whitespace is trimmed before counting')
  assert.equal(pageText.isDisplayNameTooLong('a'.repeat(65)), true, '65 ASCII chars exceed 64 code points')

  assert.equal(settingsSrc.includes('maxLength={DISPLAY_NAME_MAX}'), false, 'ProfileSetting input must not set HTML maxLength')
  assert.ok(settingsSrc.includes('isDisplayNameTooLong(display)'), 'ProfileSetting validates via Unicode code points')
  assert.equal(adminSrc.includes('id="cu-name" className="input" disabled={localOff} value={name} maxLength={64}'), false, 'CreateUserDialog must not set HTML maxLength=64')
  assert.ok(adminSrc.includes('isDisplayNameTooLong(name)'), 'CreateUserDialog validates via Unicode code points')

  i18n.setLang('zh-CN')
  const errZh = new apiMod.ApiError(400, 'display_name_too_long', 'display name is too long')
  assert.equal(errZh.human, '显示名称不能超过 64 个字符。')

  i18n.setLang('en')
  const errEn = new apiMod.ApiError(400, 'display_name_too_long', 'display name is too long')
  assert.equal(errEn.human, 'Display name must be 64 characters or fewer.')
}

// ============================================================================
// Review #1: popstate back/forward confirmation, desktop modal nav guard, OPEN_SETTINGS confirm
// ============================================================================
{
  // Put router at /settings/sysconf/storage cleanly via navigate
  router.navigate('/settings/sysconf/storage', true)
  let navEvents = 0
  const offNav = router.onNavigate(() => {
    navEvents += 1
  })
  let poppedTo = null
  let poppedProceed = null
  const offGuard = router.registerNavGuard((to, proceed) => {
    poppedTo = to
    poppedProceed = proceed
    return true
  })

  // Simulate browser Back to /hosts on bare mock history (no history.go / navigation):
  // guard intercepts WITHOUT calling history.pushState (never truncates history before confirmation),
  // and does not notify route listeners until confirmed.
  const pushBefore = pushCalls.length
  curPath = '/hosts'
  curSearch = ''
  curHash = ''
  for (const fn of popListeners) fn()
  assert.equal(poppedTo, '/hosts', 'popstate guard received popped target URL')
  assert.equal(pushCalls.length, pushBefore, 'blocked popstate must NEVER call history.pushState before confirmation')
  assert.equal(navEvents, 0, 'cancelled popstate must not notify route listeners')

  // Simulate browser Forward to /admin/users and confirm via proceed()
  poppedTo = null
  poppedProceed = null
  curPath = '/admin/users'
  for (const fn of popListeners) fn()
  assert.equal(poppedTo, '/admin/users')
  assert.equal(navEvents, 0)
  poppedProceed()
  assert.equal(curPath, '/admin/users', 'confirming popstate moves to target URL')
  assert.equal(navEvents, 1, 'confirming popstate notifies listeners once')

  offGuard()
  // Without guard, popstate notifies listeners immediately without calling pushState
  const pushBeforeUnblocked = pushCalls.length
  curPath = '/hosts'
  for (const fn of popListeners) fn()
  assert.equal(pushCalls.length, pushBeforeUnblocked, 'unblocked popstate does not call pushState')
  assert.equal(navEvents, 2)
  offNav()

  // Desktop SettingsWorkbench registers nav guard in modal mode too (no `if (modal) return` before registerNavGuard)
  assert.equal(
    /if \(modal\) return\s+return registerNavGuard/.test(settingsSrc),
    false,
    'Desktop settings modal must also register the SPA nav guard',
  )
  // OPEN_SETTINGS target change checks hasDirtyRef before switching modalCat/modalSub
  assert.ok(
    settingsSrc.includes('handledTargetNonce') && settingsSrc.includes('setLeaveAction(() => applyTarget)'),
    'Open settings modal confirms before switching to a new OPEN_SETTINGS target when dirty',
  )
}

// ============================================================================
// Review #2: Esc & backdrop click open Confirm via Dialog.onGuardedClose
// ============================================================================
{
  assert.ok(uiSrc.includes('onGuardedClose?: () => void'), 'Dialog supports generic onGuardedClose')
  assert.ok(settingsSrc.includes('onGuardedClose={() => setGuardedCloseNonce'), 'SettingsDialog wires onGuardedClose to guarded close flow')
}

// ============================================================================
// Review #3: Inner dialog drafts, mandatory leave guard (independent of confirmLeave), UpdateNotice confirm
// ============================================================================
{
  // Mandatory draft check prompts even with confirmLeave disabled
  let innerDirty = true
  const offMandatory = leaveGuard.registerDraftCheck(() => innerDirty, { alwaysConfirm: true })
  assert.equal(
    leaveGuard.shouldConfirmLeave({
      enabled: false,
      bypassUntil: 0,
      now: 1000,
      openTerminals: 0,
      hasDrafts: leaveGuard.hasTrackedDrafts(),
      hasMandatoryDrafts: leaveGuard.hasMandatoryDrafts(),
    }),
    true,
    'system settings drafts must prompt on reload/close even when confirmLeave is false',
  )
  innerDirty = false
  assert.equal(
    leaveGuard.shouldConfirmLeave({
      enabled: false,
      bypassUntil: 0,
      now: 1000,
      openTerminals: 0,
      hasDrafts: leaveGuard.hasTrackedDrafts(),
      hasMandatoryDrafts: leaveGuard.hasMandatoryDrafts(),
    }),
    false,
  )
  offMandatory()

  assert.ok(llmDlgSrc.includes('onDirty?: (dirty: boolean) => void'), 'LlmConnectionDialog reports dirty state to parent')
  assert.ok(llmDlgSrc.includes('onGuardedClose={close}') && llmDlgSrc.includes('setDiscardAsk(true)'), 'LlmConnectionDialog confirms before discarding unsaved changes')
  assert.ok(adminSysSrc.includes('auxDialogDirty || speechDialogDirty || defaultsDialogDirty'), 'AdminSystemSettings combines inner dialog dirty states into outer guard')
  assert.ok(adminSysSrc.includes('{ alwaysConfirm: true }'), 'AdminSystemSettings registers mandatory beforeunload draft check')
  assert.ok(appSrc.includes('if (hasTrackedDrafts())') && appSrc.includes('setReloadAsk(true)'), 'UpdateNotice confirms before reloading when unsaved drafts exist')
}

// ============================================================================
// Review #4: Security policy confirm dialog does not leak across groups
// ============================================================================
{
  assert.ok(adminPhase2Src.includes('mountedRef.current'), 'SecurityPolicyRows guards async impact result against unmount')
  assert.ok(adminSysSrc.includes("if (sub !== 'security') setSecurityDialog(null)"), 'AdminSystemSettings clears securityDialog when leaving security subpage')
  assert.ok(adminSysSrc.includes("{sub === 'security' && securityDialog}"), 'Security policy confirm dialog only renders on security subpage')
}

// ============================================================================
// Review #5: Legacy /admin/settings#sys-setting-xxx field anchors & login hash retention
// ============================================================================
{
  assert.deepEqual(settingsNav.parseLegacyAdminSettingsTarget('#sys-setting-recording'), {
    sub: 'storage',
    focusItem: 'recording',
  })
  assert.deepEqual(settingsNav.parseLegacyAdminSettingsTarget('#sys-setting-recording_days-label'), {
    sub: 'storage',
    focusItem: 'recording_days',
  })
  assert.deepEqual(settingsNav.parseLegacyAdminSettingsTarget('#sys-setting-detach_timeout-unit'), {
    sub: 'sessions',
    focusItem: 'detach_timeout',
  })
  assert.deepEqual(settingsNav.parseLegacyAdminSettingsTarget('#sys-setting-aux_llm_base_url'), {
    sub: 'aux_llm',
    focusItem: 'aux_llm_conn',
  })
  assert.deepEqual(settingsNav.parseLegacyAdminSettingsTarget('#sys-setting-aux_llm_thought_default_mode'), {
    sub: 'aux_llm',
    focusItem: 'aux_llm_thought_defaults',
  })
  assert.deepEqual(settingsNav.parseLegacyAdminSettingsTarget('#sys-setting-speech_model'), {
    sub: 'speech',
    focusItem: 'speech_conn',
  })
  assert.deepEqual(settingsNav.parseLegacyAdminSettingsTarget('#sys-setting-security_require_totp'), {
    sub: 'security',
    focusItem: 'security_require_totp',
  })
  assert.deepEqual(settingsNav.parseLegacyAdminSettingsTarget('#security'), {
    sub: 'security',
    focusItem: null,
  })
  assert.deepEqual(settingsNav.parseLegacyAdminSettingsTarget('#unknown'), {
    sub: null,
    focusItem: null,
  })

  // safeNextPath preserves hash fragment through login redirect
  assert.equal(
    router.safeNextPath('?next=' + encodeURIComponent('/admin/settings#security')),
    '/admin/settings#security',
  )
  assert.equal(
    router.safeNextPath('?next=' + encodeURIComponent('/admin/settings#sys-setting-recording')),
    '/admin/settings#sys-setting-recording',
  )

  assert.ok(appSrc.includes('location.pathname + location.search + location.hash'), 'unauthorized redirect preserves hash')
  assert.ok(appSrc.includes('path + location.search + location.hash'), 'unauthenticated route redirect preserves hash')
  assert.ok(
    appSrc.includes('const hash = useHash()') && appSrc.includes('parseLegacyAdminSettingsTarget(hash)'),
    'AdminSettingsRedirect follows live hash via useHash() (StrictMode-safe)',
  )
}

// ============================================================================
// Review #6: Search ranking prioritizes exact title > title contains > item keywords > subpage keywords
// ============================================================================
{
  i18n.setLang('zh-CN')
  const exactTotp = settingsNav.filterSettingsNav({ query: '强制两步验证', isAdmin: true, hasRecordings: false })
  assert.equal(exactTotp.items[0]?.id, 'security_require_totp', 'exact title match must be first for Enter')

  const partialRetention = settingsNav.filterSettingsNav({ query: '保留天数', isAdmin: true, hasRecordings: false })
  assert.equal(partialRetention.items[0]?.id, 'recording_days', 'title-contains match ranks above subpage-keyword matches')

  const twoStep = settingsNav.filterSettingsNav({ query: '两步验证', isAdmin: true, hasRecordings: false })
  assert.equal(twoStep.items[0]?.id, 'twoStep', 'exact title 两步验证 ranks first')
  assert.equal(twoStep.items[1]?.id, 'security_require_totp', 'title-contains 强制两步验证 ranks second')

  const gpuRes = settingsNav.filterSettingsNav({ query: 'GPU', isAdmin: true, hasRecordings: false })
  assert.equal(gpuRes.items[0]?.id, 'webgl', 'item-keyword match ranks above sibling subpage-keyword matches')

  i18n.setLang('en')
  const exactTotpEn = settingsNav.filterSettingsNav({ query: 'Require two-step sign-in', isAdmin: true, hasRecordings: false })
  assert.equal(exactTotpEn.items[0]?.id, 'security_require_totp', 'en exact title match must be first')
}

// ============================================================================
// Review #7: Command palette navigates in-place on full-page /settings/sysconf/... without stacking modal
// ============================================================================
{
  assert.ok(
    settingsSrc.includes("location.pathname === '/settings' || location.pathname.startsWith('/settings/')") &&
      settingsSrc.includes('if (isDesktopSettings() && !onFullSettingsPage)'),
    'openSettingsModal navigates in-place (through nav guard) when already on full-page /settings/...',
  )
  assert.ok(
    appSrc.includes("if (pathRef.current === '/settings' || pathRef.current.startsWith('/settings/')) return"),
    'SettingsModalHost refuses to stack a modal over full-page /settings/...',
  )
}

// ============================================================================
// Review #8: Broadcast corral:sysconf-saved on save; CorraldPolicyStatus re-fetches
// ============================================================================
{
  assert.ok(adminSysSrc.includes("export const SYSCONF_SAVED_EVENT = 'corral:sysconf-saved'"), 'AdminSystemSettings exports corral:sysconf-saved')
  assert.ok(adminSysSrc.includes('broadcastSysconfSaved('), 'AdminSystemSettings broadcasts event after saving')
  assert.ok(
    adminSrc.includes('SYSCONF_SAVED_EVENT') && adminSrc.includes('window.addEventListener(SYSCONF_SAVED_EVENT'),
    'CorraldPolicyStatus re-fetches policy on corral:sysconf-saved',
  )
}

// ============================================================================
// Review #9 (Round 3 + Leftover Items 3 & 4): Leave guard + browser history rules
// Back / Forward / go(delta) / Link / Close modal (Cancel & Discard) must leave
// the exact same history stack & index as navigating with no guard.
// ============================================================================
{
  assert.ok(
    settingsSrc.includes('key={discardNonce}') && settingsSrc.includes('setDiscardNonce((n) => n + 1)'),
    'Settings remounts SettingsCategoryContent via discardNonce on discard confirm so same-subpage drafts reset',
  )
  assert.ok(
    settingsSrc.includes("const sourcePath = from.split(/[?#]/)[0]") &&
      settingsSrc.includes("const fromAdminSettings = modal && sourcePath === '/admin/settings'"),
    'Settings nav guard uses router-supplied `from` URL (not mutated location.pathname) to detect leaving /admin/settings',
  )
  assert.ok(
    appSrc.includes('!isPendingHistoryNavigation()'),
    'app.tsx SettingsDialog onClose does not overwrite /admin/settings with / while a guarded history navigation is in flight',
  )

  const savedHistory = { ...globalThis.history }
  function createMockBrowserHistory(initialUrl = '/', asyncGo = false) {
    const entries = [{ url: initialUrl, state: null }]
    let idx = 0
    const pendingTasks = []
    const syncLoc = () => {
      curState = entries[idx].state
      applyStubUrl(entries[idx].url)
    }
    const flushOne = () => {
      const fn = pendingTasks.shift()
      if (fn) fn()
    }
    const flush = () => {
      while (pendingTasks.length > 0) flushOne()
    }
    const go = (delta) => {
      const next = idx + delta
      if (next < 0 || next >= entries.length) return
      const run = () => {
        idx = next
        syncLoc()
        for (const fn of popListeners) fn()
      }
      if (asyncGo) pendingTasks.push(run)
      else run()
    }
    const hist = {
      get state() {
        return entries[idx].state
      },
      get length() {
        return entries.length
      },
      pushState(s, _t, url) {
        const nextUrl = url === '' || url == null ? entries[idx].url : String(url)
        entries.splice(idx + 1)
        entries.push({ url: nextUrl, state: s })
        idx = entries.length - 1
        syncLoc()
      },
      replaceState(s, _t, url) {
        const nextUrl = url === '' || url == null ? entries[idx].url : String(url)
        entries[idx] = { url: nextUrl, state: s }
        syncLoc()
      },
      go,
      back() {
        go(-1)
      },
      forward() {
        go(1)
      },
      // Simulate native location.hash = '#...' pushing an unstamped entry (state = null)
      nativeHashPush(hash) {
        const base = entries[idx].url.split('#')[0]
        entries.splice(idx + 1)
        entries.push({ url: base + hash, state: null })
        idx = entries.length - 1
        syncLoc()
        for (const fn of popListeners) fn()
      },
      urls: () => entries.map((e) => e.url),
      index: () => idx,
      flush,
      flushOne,
    }
    syncLoc()
    return hist
  }

  try {
    // --- Mode A: Synchronous history.go (Back, Forward, go(±2), Link, Cancel & Discard) ---
    {
      const hist = createMockBrowserHistory('/', false)
      globalThis.history = hist
      router.navigate('/admin/settings#security')
      router.navigate('/admin/settings#storage')
      assert.deepEqual(hist.urls(), ['/', '/admin/settings#security', '/admin/settings#storage'])
      assert.equal(hist.index(), 2)

      let pendingProceed = null
      let lastFrom = ''
      let lastTo = ''
      const off = router.registerNavGuard((to, proceed, from) => {
        lastTo = to
        lastFrom = from
        pendingProceed = proceed
        return true
      })

      // 1) Back with draft -> Cancel (Keep editing): stack & index unchanged
      globalThis.history.back()
      assert.equal(lastFrom, '/admin/settings#storage', 'Back guard sees source URL #storage')
      assert.equal(lastTo, '/admin/settings#security', 'Back guard sees target URL #security')
      assert.equal(curPath + curHash, '/admin/settings#storage')
      assert.deepEqual(hist.urls(), ['/', '/admin/settings#security', '/admin/settings#storage'])
      assert.equal(hist.index(), 2)
      pendingProceed = null // user clicked Cancel

      // 2) Back with draft -> Discard: lands on #security, forward entry #storage preserved
      globalThis.history.back()
      assert.equal(typeof pendingProceed, 'function')
      off()
      pendingProceed()
      assert.equal(curPath + curHash, '/admin/settings#security', 'confirmed Back lands on #security')
      assert.deepEqual(hist.urls(), ['/', '/admin/settings#security', '/admin/settings#storage'], 'no duplicate #security')
      assert.equal(hist.index(), 1)

      // 3) Item 3: Forward with draft from #security -> #storage -> Cancel, then Discard
      let fwdProceed = null
      const offFwd = router.registerNavGuard((to, proceed, from) => {
        lastTo = to
        lastFrom = from
        fwdProceed = proceed
        return true
      })
      // Cancel on Forward: stays on #security, forward #storage intact, back / intact
      globalThis.history.forward()
      assert.equal(lastFrom, '/admin/settings#security', 'Forward guard sees source #security')
      assert.equal(lastTo, '/admin/settings#storage', 'Forward guard sees target #storage')
      assert.equal(curPath + curHash, '/admin/settings#security')
      assert.deepEqual(hist.urls(), ['/', '/admin/settings#security', '/admin/settings#storage'])
      assert.equal(hist.index(), 1)
      fwdProceed = null

      // Discard on Forward: lands on #storage (index 2), pressing Forward again is a NO-OP (does NOT return to #security!)
      globalThis.history.forward()
      offFwd()
      fwdProceed()
      assert.equal(curPath + curHash, '/admin/settings#storage', 'confirmed Forward lands on #storage')
      assert.deepEqual(hist.urls(), ['/', '/admin/settings#security', '/admin/settings#storage'], 'no extra entry left after #storage')
      assert.equal(hist.index(), 2)
      globalThis.history.forward()
      assert.equal(curPath + curHash, '/admin/settings#storage', 'Forward again stays on #storage (does not bounce back to #security)')
      assert.equal(hist.index(), 2)

      // 4) Multi-step history.go(-2) with draft -> Cancel & Discard
      let goProceed = null
      const offGo = router.registerNavGuard((to, proceed, from) => {
        lastFrom = from
        lastTo = to
        goProceed = proceed
        return true
      })
      globalThis.history.go(-2)
      assert.equal(lastFrom, '/admin/settings#storage')
      assert.equal(lastTo, '/')
      assert.equal(hist.index(), 2)
      assert.deepEqual(hist.urls(), ['/', '/admin/settings#security', '/admin/settings#storage'])
      offGo()
      goProceed()
      assert.equal(curPath + curHash, '/')
      assert.equal(hist.index(), 0)
      assert.deepEqual(hist.urls(), ['/', '/admin/settings#security', '/admin/settings#storage'])
      // Subsequent Forward goes straight to #security, then #storage
      globalThis.history.forward()
      assert.equal(curPath + curHash, '/admin/settings#security')
      globalThis.history.forward()
      assert.equal(curPath + curHash, '/admin/settings#storage')

      // 5) Link click (navigate) with draft -> Cancel keeps stack, Discard pushes once
      let linkProceed = null
      const offLink = router.registerNavGuard((to, proceed, from) => {
        lastFrom = from
        lastTo = to
        linkProceed = proceed
        return true
      })
      router.navigate('/admin/users')
      assert.equal(lastFrom, '/admin/settings#storage')
      assert.equal(lastTo, '/admin/users')
      assert.equal(curPath + curHash, '/admin/settings#storage', 'blocked link does not mutate URL')
      assert.deepEqual(hist.urls(), ['/', '/admin/settings#security', '/admin/settings#storage'])
      assert.equal(hist.index(), 2)
      offLink()
      linkProceed()
      assert.equal(curPath + curHash, '/admin/users', 'confirmed link lands on /admin/users')
      assert.deepEqual(hist.urls(), ['/', '/admin/settings#security', '/admin/settings#storage', '/admin/users'])
      assert.equal(hist.index(), 3)
      globalThis.history.back()
      assert.equal(curPath + curHash, '/admin/settings#storage')

      // 6) Native hash push (location.hash = '#features') with draft -> Cancel & Discard
      let hashProceed = null
      const offHash = router.registerNavGuard((to, proceed, from) => {
        lastFrom = from
        lastTo = to
        hashProceed = proceed
        return true
      })
      hist.nativeHashPush('#features')
      assert.equal(lastFrom, '/admin/settings#storage')
      assert.equal(lastTo, '/admin/settings#features')
      assert.equal(curPath + curHash, '/admin/settings#storage', 'blocked native hash push reverts to #storage')
      offHash()
      hashProceed()
      assert.equal(curPath + curHash, '/admin/settings#features', 'confirmed native hash push lands on #features')
      globalThis.history.back()
      assert.equal(curPath + curHash, '/admin/settings#storage')

      // 7) pushHistoryState / replaceHistoryState keep history index in sync for Back/Forward
      router.pushHistoryState({ corralSub: true }, '')
      assert.equal(hist.index(), 3)
      globalThis.history.back()
      assert.equal(hist.index(), 2)
      assert.equal(curPath + curHash, '/admin/settings#storage')
    }

    // --- Mode B: Asynchronous history.go (Item 4: leaving /admin/settings via Back) ---
    {
      const hist = createMockBrowserHistory('/hosts', true)
      globalThis.history = hist
      router.navigate('/admin/settings#storage')
      assert.deepEqual(hist.urls(), ['/hosts', '/admin/settings#storage'])
      assert.equal(hist.index(), 1)

      let modalOpen = true
      let sawFromAdminSettings = false
      let pendingProceed = null
      const off = router.registerNavGuard((to, proceed, from) => {
        const sourcePath = from.split(/[?#]/)[0]
        sawFromAdminSettings = sourcePath === '/admin/settings'
        pendingProceed = () => {
          // Even if a caller erroneously tried onClose while history navigation is pending,
          // isPendingHistoryNavigation() blocks overwriting /admin/settings with /.
          proceed()
          if (location.pathname === '/admin/settings' && !router.isPendingHistoryNavigation()) {
            router.navigate('/', true)
          }
        }
        return true
      })
      const unsub = router.onNavigate(() => {
        if (location.pathname !== '/admin/settings') modalOpen = false
      })

      // User presses Back from /admin/settings#storage -> /hosts (async!)
      globalThis.history.back()
      hist.flushOne() // delivers initial Back popstate (blocked -> schedules async revert)
      assert.equal(sawFromAdminSettings, true, 'Item 4: guard receives from="/admin/settings#storage" even though location is already /hosts')
      assert.equal(router.isPendingHistoryNavigation(), true, 'pendingRevert is active while async revert is in flight')

      // Even if Discard is clicked BEFORE async revert settles, router queues proceed cleanly!
      off()
      pendingProceed()
      assert.equal(router.isPendingHistoryNavigation(), true)
      hist.flush() // completes revert -> triggers proceed -> completes Back to /hosts
      unsub()

      assert.equal(curPath + curHash, '/hosts', 'Item 4: confirmed Back lands on /hosts')
      assert.equal(modalOpen, false, 'Item 4: modal closes once path leaves /admin/settings')
      assert.deepEqual(hist.urls(), ['/hosts', '/admin/settings#storage'], 'Item 4: /admin/settings#storage entry is NOT overwritten with /')
      assert.equal(hist.index(), 0)

      // Pressing Forward must reopen /admin/settings#storage, NOT /!
      globalThis.history.forward()
      hist.flush()
      assert.equal(curPath + curHash, '/admin/settings#storage', 'Item 4: Forward after leaving /admin/settings returns to /admin/settings#storage')
      assert.equal(hist.index(), 1)
    }

    // --- Mode C (Round 2 Findings #2 & #3): Unstamped entries, mid-confirm push, rapid double Back, timeout ---
    {
      // Helper: create a browser history starting with arbitrary pre-existing entries & index.
      function createPresetHistory(initialEntries, startIdx, asyncGo = false) {
        const entries = initialEntries.map((e) => ({ url: e.url, state: e.state }))
        let idx = startIdx
        const pendingTasks = []
        const syncLoc = () => {
          curState = entries[idx].state
          applyStubUrl(entries[idx].url)
        }
        const flushOne = () => {
          const fn = pendingTasks.shift()
          if (fn) fn()
        }
        const flush = () => {
          while (pendingTasks.length > 0) flushOne()
        }
        const go = (delta) => {
          const next = idx + delta
          if (next < 0 || next >= entries.length) return
          const run = () => {
            idx = next
            syncLoc()
            for (const fn of popListeners) fn()
          }
          if (asyncGo) pendingTasks.push(run)
          else run()
        }
        const hist = {
          get state() {
            return entries[idx].state
          },
          get length() {
            return entries.length
          },
          pushState(s, _t, url) {
            const nextUrl = url === '' || url == null ? entries[idx].url : String(url)
            entries.splice(idx + 1)
            entries.push({ url: nextUrl, state: s })
            idx = entries.length - 1
            syncLoc()
          },
          replaceState(s, _t, url) {
            const nextUrl = url === '' || url == null ? entries[idx].url : String(url)
            entries[idx] = { url: nextUrl, state: s }
            syncLoc()
          },
          go,
          back() {
            go(-1)
          },
          forward() {
            go(1)
          },
          // Deliver a raw popstate moving to an absolute index without waiting in the queue
          // (simulates a user pressing Back a second time before an async revert settles).
          deliverDirectPop(targetIdx) {
            idx = targetIdx
            syncLoc()
            for (const fn of popListeners) fn()
          },
          // Fire hashchange directly on the current entry (simulates hash-only updates).
          fireHashChange(newHash) {
            const base = entries[idx].url.split('#')[0]
            entries[idx] = { url: base + newHash, state: entries[idx].state }
            syncLoc()
            for (const fn of hashListeners) fn()
          },
          urls: () => entries.map((e) => e.url),
          states: () => entries.map((e) => e.state),
          index: () => idx,
          pendingCount: () => pendingTasks.length,
          flush,
          flushOne,
        }
        syncLoc()
        return hist
      }

      // C1 (Finding #2 + Round 3 #2): Back to unstamped pre-Corral entry (no __corralIdx, no Navigation API):
      // must NOT guess direction, must NOT mutate /pre-corral's state, must NOT call pushState (never
      // truncate intermediate /hosts or forward entries before confirmation), and must NOT leave pendingRevert stuck.
      {
        const preState = { external: 'pre-corral' }
        const hist = createPresetHistory(
          [
            { url: '/pre-corral', state: preState },
            { url: '/hosts', state: null },
          ],
          1,
          false,
        )
        globalThis.history = hist
        router.navigate('/admin/settings#storage')
        assert.deepEqual(hist.urls(), ['/pre-corral', '/hosts', '/admin/settings#storage'])
        assert.equal(hist.index(), 2)

        let lastFrom = ''
        let lastTo = ''
        let pendingProceed = null
        const off = router.registerNavGuard((to, proceed, from) => {
          lastFrom = from
          lastTo = to
          pendingProceed = proceed
          return true
        })

        // Jump straight back to pre-Corral unstamped entry at index 0 (go(-2)):
        let navEvents = 0
        const offNav0 = router.onNavigate(() => {
          navEvents += 1
        })
        globalThis.history.go(-2)
        offNav0()
        assert.equal(lastFrom, '/admin/settings#storage')
        assert.equal(lastTo, '/pre-corral')
        assert.equal(navEvents, 0, 'C1: blocked Back must not unmount Settings UI')
        assert.deepEqual(
          hist.urls(),
          ['/pre-corral', '/hosts', '/admin/settings#storage'],
          'C1: intermediate /hosts and forward /admin/settings#storage MUST NOT be truncated before confirmation',
        )
        assert.deepEqual(hist.states()[0], preState, 'C1: unstamped pre-Corral entry state must not be overwritten')
        assert.equal(router.isPendingHistoryNavigation(), false, 'C1: must not be stuck waiting for popstate')

        // Confirm Discard -> lands cleanly on /pre-corral with original state AND forward entries intact
        off()
        let discardNavs = 0
        const offNav1 = router.onNavigate(() => {
          discardNavs += 1
        })
        pendingProceed()
        offNav1()
        assert.equal(discardNavs, 1, 'C1: Discard notifies listeners once')
        assert.equal(curPath + curHash, '/pre-corral', 'C1: Discard lands cleanly on unstamped /pre-corral')
        assert.deepEqual(hist.states()[0], preState, 'C1: pre-Corral entry state remains untouched after Discard')
        assert.deepEqual(
          hist.urls(),
          ['/pre-corral', '/hosts', '/admin/settings#storage'],
          'C1: forward entries remain intact after Discard',
        )
      }

      // C2 (Finding #2 + Round 3 #2): Forward to unstamped external entry ahead of Settings
      {
        const extState = { extForward: true }
        const hist = createPresetHistory(
          [
            { url: '/hosts', state: null },
            { url: '/ext-forward', state: extState },
          ],
          0,
          false,
        )
        globalThis.history = hist
        // Stamp current entry at 0 via replaceHistoryState without truncating index 1
        router.replaceHistoryState(null, '/admin/settings#storage')
        assert.deepEqual(hist.urls(), ['/admin/settings#storage', '/ext-forward'])
        assert.equal(hist.index(), 0)

        let pendingProceed = null
        let lastTo = ''
        const off = router.registerNavGuard((to, proceed) => {
          lastTo = to
          pendingProceed = proceed
          return true
        })

        // Forward to unstamped index 1 -> Cancel does NOT mutate target state or truncate history, no stuck pendingRevert
        globalThis.history.forward()
        assert.equal(lastTo, '/ext-forward')
        assert.deepEqual(hist.urls(), ['/admin/settings#storage', '/ext-forward'], 'C2: history stack untouched before confirm')
        assert.deepEqual(hist.states()[1], extState, 'C2: unstamped forward entry state must not be mutated')
        assert.equal(router.isPendingHistoryNavigation(), false, 'C2: no stuck pendingRevert on unstamped forward')

        // Confirm Discard -> lands cleanly on /ext-forward
        off()
        pendingProceed()
        assert.equal(curPath + curHash, '/ext-forward', 'C2: Discard lands on /ext-forward')
        assert.deepEqual(hist.state, extState)
      }

      // C3 (Finding #2): Timeout fallback unblocks stuck pendingRevert and restores hashchange
      {
        const origSetTimeout = globalThis.setTimeout
        const origClearTimeout = globalThis.clearTimeout
        const timers = new Map()
        let nextTimerId = 1
        globalThis.setTimeout = (fn) => {
          const id = nextTimerId++
          timers.set(id, fn)
          return id
        }
        globalThis.clearTimeout = (id) => {
          timers.delete(id)
        }
        try {
          const hist = createPresetHistory([{ url: '/hosts', state: null }], 0, true)
          globalThis.history = hist
          router.navigate('/admin/settings#storage')
          const off = router.registerNavGuard(() => true)
          globalThis.history.back()
          hist.flushOne() // delivers initial Back -> schedules async revert + timeout
          assert.equal(router.isPendingHistoryNavigation(), true, 'C3: pendingRevert active before revert arrives')
          assert.ok(timers.size >= 1, 'C3: pendingRevert scheduled a timeout fallback')
          // Simulate dropped popstate by firing the timeout directly (without flushing revert)
          for (const fn of [...timers.values()]) fn()
          timers.clear()
          assert.equal(router.isPendingHistoryNavigation(), false, 'C3: timeout clears stuck pendingRevert')

          // hashchange must work again after timeout recovery
          let hashNotified = 0
          const offNav = router.onNavigate(() => {
            hashNotified += 1
          })
          hist.fireHashChange('#recovered')
          assert.equal(hashNotified, 1, 'C3: hashchange is not swallowed after timeout recovery')
          offNav()
          off()
        } finally {
          globalThis.setTimeout = origSetTimeout
          globalThis.clearTimeout = origClearTimeout
        }
      }

      // C4 (Finding #3): Inserting a new history entry during confirm dialog abandons stale replay
      {
        const hist = createPresetHistory([{ url: '/hosts', state: null }], 0, false)
        globalThis.history = hist
        router.navigate('/admin/settings#storage')
        assert.deepEqual(hist.urls(), ['/hosts', '/admin/settings#storage'])
        assert.equal(hist.index(), 1)

        let pendingProceed = null
        const off = router.registerNavGuard((_to, proceed) => {
          pendingProceed = proceed
          return true
        })

        // Back from index 1 -> 0 is blocked and reverted synchronously back to index 1
        globalThis.history.back()
        assert.equal(hist.index(), 1)
        assert.equal(curPath + curHash, '/admin/settings#storage')

        // While confirm dialog is open, a same-URL history entry is pushed (e.g. mobile subagent sheet)
        router.pushHistoryState({ corralSub: true }, '')
        assert.equal(hist.index(), 2)
        assert.deepEqual(hist.urls(), ['/hosts', '/admin/settings#storage', '/admin/settings#storage'])

        // User clicks Discard: stale go(-1) replay MUST be abandoned because entry index changed (2 !== 1)!
        let navCalls = 0
        const offNav = router.onNavigate(() => {
          navCalls += 1
        })
        off()
        pendingProceed()
        offNav()
        assert.equal(hist.index(), 2, 'C4: stale replay must not run go(-1) after new entry was pushed during confirm')
        assert.equal(curPath + curHash, '/admin/settings#storage', 'C4: stays at current entry when replay is abandoned')
        assert.equal(navCalls, 0)
      }

      // C5 (Finding #3): Rapid double Back racing with async pendingRevert
      {
        const hist = createPresetHistory([{ url: '/a', state: null }], 0, true)
        globalThis.history = hist
        router.navigate('/b')
        router.navigate('/admin/settings#storage')
        assert.deepEqual(hist.urls(), ['/a', '/b', '/admin/settings#storage'])
        assert.equal(hist.index(), 2)

        const seenGuards = []
        let latestProceed = null
        const off = router.registerNavGuard((to, proceed, from) => {
          seenGuards.push({ from, to })
          latestProceed = proceed
          return true
        })

        // 1st Back lands on /b (idx 1) -> blocked, schedules async revert go(+1) expecting idx 2
        globalThis.history.back()
        hist.flushOne()
        assert.deepEqual(seenGuards, [{ from: '/admin/settings#storage', to: '/b' }])
        assert.equal(router.isPendingHistoryNavigation(), true)

        // 2nd Back arrives at /a (idx 0) BEFORE the async revert to idx 2 fires!
        // Router must NOT treat idx 0 as revert completion and must preserve from='/admin/settings#storage'.
        hist.deliverDirectPop(0)
        assert.deepEqual(seenGuards, [
          { from: '/admin/settings#storage', to: '/b' },
          { from: '/admin/settings#storage', to: '/a' },
        ], 'C5: rapid 2nd Back keeps confirmed from="/admin/settings#storage" and is not mistaken for revert completion')

        // Flush remaining async revert events -> converges cleanly back on idx 2 (/admin/settings#storage)
        hist.flush()
        assert.equal(hist.index(), 2, 'C5: async revert converges back to Settings (idx 2)')
        assert.equal(curPath + curHash, '/admin/settings#storage')
        assert.equal(router.isPendingHistoryNavigation(), false)

        // Now confirming latest guard's proceed() moves cleanly to the requested target
        off()
        const targetBeforeConfirm = seenGuards.at(-1).to
        latestProceed()
        hist.flush()
        assert.equal(curPath + curHash, targetBeforeConfirm, 'C5: confirming after rapid Back lands on target')
      }

      // C6 (Round 3 New Issue #2): Native URL fragment navigation replacing the SOLE forward entry
      // (so history.length does NOT change) must still get stamped (preserving other state fields),
      // so Back -> edit draft -> Forward -> Confirm Discard -> Forward stays on target.
      {
        const hist = createMockBrowserHistory('/admin/settings#features', false)
        globalThis.history = hist
        router.navigate('/admin/settings#security')
        router.navigate('/admin/settings#old-forward')
        assert.deepEqual(hist.urls(), ['/admin/settings#features', '/admin/settings#security', '/admin/settings#old-forward'])
        globalThis.history.back()
        assert.equal(hist.index(), 1)
        const lenBefore = hist.length // 3

        // Native hash push replaces the sole forward entry -> length stays 3!
        hist.nativeHashPush('#storage')
        assert.equal(hist.length, lenBefore, 'C6: history.length unchanged when replacing sole forward entry')
        assert.equal(curPath + curHash, '/admin/settings#storage')
        assert.equal(typeof hist.state?.__corralIdx, 'number', 'C6: replaced-forward fragment entry must be stamped with __corralIdx')

        // Go Back to #security, edit draft, press Forward -> Confirm Discard -> Forward again stays on #storage
        globalThis.history.back()
        assert.equal(curPath + curHash, '/admin/settings#security')
        let pendingProceed = null
        const off = router.registerNavGuard((_to, proceed) => {
          pendingProceed = proceed
          return true
        })
        globalThis.history.forward()
        assert.equal(curPath + curHash, '/admin/settings#security', 'C6: blocked Forward reverts to #security')
        off()
        pendingProceed()
        assert.equal(curPath + curHash, '/admin/settings#storage', 'C6: confirmed Forward lands on #storage')
        globalThis.history.forward()
        assert.equal(curPath + curHash, '/admin/settings#storage', 'C6: pressing Forward again stays on #storage (no stray entry)')
      }

      // C7 (Round 3 New Issue #3): Legacy __corralIdx-only entries (no __corralGen) from pre-upgrade tabs
      // must be recognized so multi-step Back uses history.go(-delta) and NEVER truncates intermediate or forward entries.
      {
        const hist = createPresetHistory(
          [
            { url: '/hosts', state: { __corralIdx: 0 } },
            { url: '/admin/settings#features', state: { __corralIdx: 1 } },
            { url: '/admin/settings#security', state: { __corralIdx: 2 } },
            { url: '/admin/settings#storage', state: { __corralIdx: 3 } },
            { url: '/recordings', state: { __corralIdx: 4 } },
          ],
          3,
          false,
        )
        globalThis.history = hist
        // Simulate page refresh / sync on legacy entry 3 without __corralGen
        router.replaceHistoryState(hist.state, '/admin/settings#storage')
        assert.deepEqual(
          hist.urls(),
          ['/hosts', '/admin/settings#features', '/admin/settings#security', '/admin/settings#storage', '/recordings'],
        )
        assert.equal(hist.index(), 3)

        let pendingProceed = null
        const off = router.registerNavGuard((_to, proceed) => {
          pendingProceed = proceed
          return true
        })

        // Multi-step Back skipping #security (index 3 -> index 1): must revert via history.go(+2) and keep ALL 5 entries!
        globalThis.history.go(-2)
        assert.equal(hist.index(), 3, 'C7: multi-step Back across legacy entries reverts cleanly to index 3')
        assert.equal(curPath + curHash, '/admin/settings#storage')
        assert.deepEqual(
          hist.urls(),
          ['/hosts', '/admin/settings#features', '/admin/settings#security', '/admin/settings#storage', '/recordings'],
          'C7: intermediate #security and forward /recordings MUST NOT be truncated',
        )

        // Confirm Discard -> replays go(-2) to index 1 while keeping ALL 5 entries intact
        off()
        pendingProceed()
        assert.equal(hist.index(), 1, 'C7: confirmed multi-step Back lands on index 1')
        assert.equal(curPath + curHash, '/admin/settings#features')
        assert.deepEqual(
          hist.urls(),
          ['/hosts', '/admin/settings#features', '/admin/settings#security', '/admin/settings#storage', '/recordings'],
          'C7: all 5 history entries preserved after confirmed multi-step Back',
        )
      }

      // C8 (Round 3 Review #3 remainder): External history.pushState(history.state, '', location.href) clone
      // during confirm dialog MUST abandon stale replay (even when history.length does not change if Navigation API is present).
      {
        const origNav = globalThis.navigation
        try {
          let navSeq = 1
          const navIds = []
          const hist = createPresetHistory(
            [
              { url: '/hosts', state: null },
              { url: '/admin/settings#storage', state: null },
              { url: '/recordings', state: null },
            ],
            0,
            false,
          )
          // Wrap hist to maintain per-entry unique Navigation API ids (matching Chromium navigation.currentEntry)
          const origPush = hist.pushState.bind(hist)
          const origReplace = hist.replaceState.bind(hist)
          navIds.push(`nav-${navSeq++}`, `nav-${navSeq++}`, `nav-${navSeq++}`)
          hist.pushState = (s, t, u) => {
            const at = hist.index()
            origPush(s, t, u)
            navIds.splice(at + 1)
            navIds.push(`nav-${navSeq++}`)
          }
          hist.replaceState = (s, t, u) => {
            origReplace(s, t, u)
          }
          globalThis.navigation = {
            get currentEntry() {
              const i = hist.index()
              return { id: navIds[i], index: i }
            },
          }
          globalThis.history = hist
          router.navigate('/admin/settings#storage')
          router.navigate('/recordings')
          globalThis.history.back() // now at index 1 (/admin/settings#storage) with 1 forward entry (/recordings), length=3
          assert.equal(hist.index(), 1)
          assert.equal(hist.length, 3)

          let pendingProceed = null
          const off = router.registerNavGuard((_to, proceed) => {
            pendingProceed = proceed
            return true
          })
          // Back to /hosts -> blocked & reverted to index 1
          globalThis.history.back()
          assert.equal(hist.index(), 1)

          // External script clones history.state verbatim onto same URL, replacing the 1 forward entry (length STAYS 3!)
          const clonedState = structuredClone(hist.state)
          hist.pushState(clonedState, '', location.pathname + location.search + location.hash)
          assert.equal(hist.index(), 2)
          assert.equal(hist.length, 3, 'C8: history.length stayed 3 after cloning state over sole forward entry')

          // User clicks Discard -> stale replay MUST be abandoned because Navigation API entry id changed!
          let navCalls = 0
          const offNav = router.onNavigate(() => {
            navCalls += 1
          })
          off()
          pendingProceed()
          offNav()
          assert.equal(hist.index(), 2, 'C8: stale replay MUST be abandoned after external history.pushState(history.state, ...)')
          assert.equal(navCalls, 0)
        } finally {
          if (origNav === undefined) delete globalThis.navigation
          else globalThis.navigation = origNav
        }
      }
    }
  } finally {
    globalThis.history = savedHistory
  }
}

console.log('test-ux12-sysconf: all checks passed')
