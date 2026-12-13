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
const pageTextUrl = loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl })
const pageText = await import(pageTextUrl)
const settingsLogicUrl = loadTs('../src/pages/adminSettingsLogic.ts', {
  '../i18n': i18nUrl,
  './pageText': pageTextUrl,
})
const settingsLogic = await import(settingsLogicUrl)
const docLinksUrl = loadTs('../src/lib/docLinks.ts')
const docLinks = await import(docLinksUrl)
const translateLogicUrl = loadTs('../src/pages/translateSettingsLogic.ts', { '../i18n': i18nUrl })
const translateLogic = await import(translateLogicUrl)
const speechLogicUrl = loadTs('../src/pages/speechSettingsLogic.ts', { '../i18n': i18nUrl })
const speechLogic = await import(speechLogicUrl)

const adminSrc = readFileSync(fileURLToPath(new URL('../src/pages/Admin.tsx', import.meta.url)), 'utf8')
const adminPhase2Src = readFileSync(fileURLToPath(new URL('../src/pages/AdminPhase2.tsx', import.meta.url)), 'utf8')
const adminSysSrc = readFileSync(fileURLToPath(new URL('../src/pages/AdminSystemSettings.tsx', import.meta.url)), 'utf8')
const authSrc = readFileSync(fileURLToPath(new URL('../src/pages/Auth.tsx', import.meta.url)), 'utf8')
const llmDlgSrc = readFileSync(fileURLToPath(new URL('../src/components/LlmConnectionDialog.tsx', import.meta.url)), 'utf8')
const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
const appSrc = readFileSync(fileURLToPath(new URL('../src/app.tsx', import.meta.url)), 'utf8')
const readmeEn = readFileSync(fileURLToPath(new URL('../../README.md', import.meta.url)), 'utf8')
const readmeZh = readFileSync(fileURLToPath(new URL('../../README.zh-CN.md', import.meta.url)), 'utf8')

// A01: README distinguishes deployment-only env vars from Admin System Settings.
{
  assert.ok(readmeEn.includes('Deployment-only (restart required)'))
  assert.ok(readmeEn.includes('CORRAL_ALLOWED_NETWORKS'))
  assert.ok(readmeZh.includes('仅部署时配置（需重启）'))
  assert.ok(readmeZh.includes('CORRAL_ALLOWED_NETWORKS'))
}

// A17: Custom tmux socket diagnostic note renders socket name in both languages.
{
  i18n.setLang('zh-CN')
  const zhCustom = i18n.t('hostDiag.note.tmux_no_sessions_custom_socket', { socket: 'team' })
  assert.ok(zhCustom.includes('team'))
  assert.ok(!zhCustom.includes('默认'))
  i18n.setLang('en')
  const enCustom = i18n.t('hostDiag.note.tmux_no_sessions_custom_socket', { socket: '/tmp/work.sock' })
  assert.ok(enCustom.includes('/tmp/work.sock'))
  assert.ok(!enCustom.includes('default'))
}

// A31 & A32: Disable & Reset dialogs list full impact (logins, sessions/plain shell,
// forwards/VS Code, PATs) and refresh users, sessions, and tokens tabs; Invites & Tokens
// panels include refresh buttons.
{
  assert.ok(adminSrc.includes('function UserAccessImpactList'))
  assert.ok(adminSrc.includes('function DisableUserDialog'))
  assert.ok(adminSrc.includes('<UserAccessImpactList user={user} fallbackTokens={fallbackTokens} />'))
  assert.ok(adminSrc.includes('admin.impact.loginsCount'))
  assert.ok(adminSrc.includes('admin.impact.sessionsCount'))
  assert.ok(adminSrc.includes('admin.impact.forwardsCodeCount'))
  assert.ok(adminSrc.includes('admin.impact.tokensCount'))

  i18n.setLang('zh-CN')
  assert.ok(i18n.t('admin.impact.sessionsCount', { n: 2 }).includes('普通 shell 中的进程会终止'))
  assert.ok(i18n.t('admin.impact.tokensCount', { n: 3 }).includes('3'))
  i18n.setLang('en')
  assert.ok(i18n.t('admin.impact.sessionsCount', { n: 2 }).includes('plain shell processes will terminate'))
  assert.ok(i18n.t('admin.impact.tokensCount', { n: 3 }).includes('3'))

  // ResetDialog and DisableUserDialog both refresh sessions and tokens.
  const resetIdx = adminSrc.indexOf('<ResetDialog')
  assert.ok(resetIdx > 0)
  const resetSnippet = adminSrc.slice(resetIdx, resetIdx + 360)
  assert.ok(resetSnippet.includes('load()') && resetSnippet.includes('loadSessions()') && resetSnippet.includes('loadTokens()'))

  const disableIdx = adminSrc.indexOf('<DisableUserDialog')
  assert.ok(disableIdx > 0)
  const disableSnippet = adminSrc.slice(disableIdx, disableIdx + 360)
  assert.ok(disableSnippet.includes('load()') && disableSnippet.includes('loadSessions()') && disableSnippet.includes('loadTokens()'))

  // InvitesPanel and TokensPanel both have Refresh buttons calling onRetry.
  const invIdx = adminSrc.indexOf('function InvitesPanel(')
  const tokIdx = adminSrc.indexOf('function TokensPanel(')
  assert.ok(adminSrc.slice(invIdx, tokIdx).includes("t('admin.sessions.refresh')"))
  assert.ok(adminSrc.slice(tokIdx, tokIdx + 1200).includes("t('admin.sessions.refresh')"))
}

// A33: userSignInSummary & userAuthMethodsText respect CORRAL_LOCAL_LOGIN policy.
{
  const memberPwOnly = { has_password: true, role: 'member', sso: [] }
  const memberBoth = { has_password: true, role: 'member', sso: [{ issuer: 'https://id.example.com', subject: 's1' }] }
  const adminBoth = { has_password: true, role: 'admin', sso: [{ issuer: 'https://id.example.com', subject: 's2' }] }

  i18n.setLang('zh-CN')
  assert.equal(pageText.userSignInSummary(memberPwOnly, 'all'), '密码登录')
  assert.equal(pageText.userSignInSummary(memberPwOnly, 'admins'), '密码登录已禁用')
  assert.equal(pageText.userSignInSummary(memberBoth, 'admins'), '仅 SSO')
  assert.equal(pageText.userSignInSummary(adminBoth, 'admins'), '密码 · SSO')
  assert.equal(pageText.userSignInSummary(adminBoth, 'off'), '仅 SSO')

  assert.equal(pageText.userAuthMethodsText(memberPwOnly, 'admins'), '不可用（密码登录已禁用）')
  assert.equal(pageText.userAuthMethodsText(memberBoth, 'admins'), '单点登录')
  assert.equal(pageText.userAuthMethodsText(adminBoth, 'admins'), '密码、单点登录')

  i18n.setLang('en')
  assert.equal(pageText.userSignInSummary(memberPwOnly, 'admins'), 'Password disabled')
  assert.equal(pageText.userSignInSummary(memberBoth, 'admins'), 'SSO only')
  assert.equal(pageText.userAuthMethodsText(memberPwOnly, 'off'), 'Unavailable (password sign-in disabled)')

  assert.ok(adminSrc.includes('userSignInSummary(u, boot?.local_login)'))
  assert.ok(adminPhase2Src.includes('userAuthMethodsText(d, boot?.local_login)'))
  assert.ok(adminPhase2Src.includes('userAuthMethodsText(detail, boot?.local_login)'))
}

// A34: Reset two-step sign-in copy reflects require_totp policy.
{
  assert.ok(adminSrc.includes("boot?.require_totp ? 'admin.resetTwoStepBodyRequired' : 'admin.resetTwoStepBody'"))
  i18n.setLang('zh-CN')
  assert.ok(i18n.t('admin.resetTwoStepBodyRequired', { name: '张三' }).includes('强制两步验证'))
  i18n.setLang('en')
  assert.ok(i18n.t('admin.resetTwoStepBodyRequired', { name: 'Alice' }).includes('two-step sign-in is required'))
}

// A35: System settings hotReloadNote accurately states login/detach timeouts affect existing sessions.
{
  i18n.setLang('zh-CN')
  const zhNote = i18n.t('admin.sysSettings.hotReloadNote')
  assert.ok(!zhNote.includes('不影响已在进行中的会话'))
  assert.ok(zhNote.includes('现有登录'))
  i18n.setLang('en')
  const enNote = i18n.t('admin.sysSettings.hotReloadNote')
  assert.ok(!enNote.includes('without affecting active sessions'))
  assert.ok(enNote.includes('existing logins'))
}

// A36 & A37: SetupPage supports SSO setup under local_login=off; InvitePage and Admin dialogs enforce local_login.
{
  assert.ok(authSrc.includes('/api/setup/oidc'))
  assert.ok(authSrc.includes("e.code === 'local_login_off'"))
  assert.ok(adminSrc.includes("admin.localLoginAdminsHint"))
  assert.ok(adminSrc.includes("admin.localLoginOffHint"))
}

// A38: AdminSystemSettings displays latest SSO failure in SystemStatusPanel.
{
  assert.ok(adminSysSrc.includes('status.sso_last_failure'))
  assert.ok(adminSysSrc.includes('admin.sysSettings.status.ssoLastFailure'))
}

// A41: settingLockText / settingLockTooltip / settingInfoDetails explain key_env_override for aux_llm and speech.
{
  const auxUrlLocked = {
    key: 'aux_llm_base_url',
    env: 'CORRAL_AUX_LLM_BASE_URL',
    group: 'aux_llm',
    type: 'string',
    value: '',
    default_value: '',
    source: 'default',
    locked: true,
    lock_reason: 'key_env_override',
  }
  const speechUrlLocked = {
    ...auxUrlLocked,
    key: 'speech_base_url',
    env: 'CORRAL_SPEECH_BASE_URL',
    group: 'speech',
  }

  i18n.setLang('zh-CN')
  assert.ok(settingsLogic.settingLockText(auxUrlLocked).includes('CORRAL_AUX_LLM_API_KEY'))
  assert.ok(settingsLogic.settingLockTooltip(auxUrlLocked).includes('CORRAL_AUX_LLM_BASE_URL'))
  assert.ok(settingsLogic.settingLockText(speechUrlLocked).includes('CORRAL_SPEECH_API_KEY'))
  assert.ok(settingsLogic.settingInfoDetails(auxUrlLocked).some((s) => s.includes('CORRAL_AUX_LLM_API_KEY')))

  i18n.setLang('en')
  assert.ok(settingsLogic.settingLockText(auxUrlLocked).includes('CORRAL_AUX_LLM_API_KEY'))
  assert.ok(settingsLogic.settingLockTooltip(speechUrlLocked).includes('CORRAL_SPEECH_BASE_URL'))
}

// A42: LlmConnectionDialog detects URL change with saved key and shows consistent re-enter guidance (no dead loop).
{
  assert.ok(llmDlgSrc.includes('urlChangedWithSavedKey'))
  assert.ok(llmDlgSrc.includes('llm.conn.apiKeyReenterHint'))
  i18n.setLang('zh-CN')
  assert.ok(!i18n.t('error.api_key_required').includes('先保存新地址'))
  i18n.setLang('en')
  assert.ok(!i18n.t('error.api_key_required').includes('save the new URL first'))
}

// A43: buildAuxConnTestPayload propagates clear_key=true when clearing saved key.
{
  const items = [
    { key: 'aux_llm_base_url', env: '', group: 'aux_llm', type: 'string', value: 'https://api.example.com/v1', default_value: '', source: 'db', locked: false },
    { key: 'aux_llm_model', env: '', group: 'aux_llm', type: 'string', value: 'gpt-4o-mini', default_value: '', source: 'db', locked: false },
    { key: 'aux_llm_api_key', env: '', group: 'aux_llm', type: 'secret', value: true, default_value: false, source: 'db', locked: false },
  ]
  const resClear = settingsLogic.buildAuxConnTestPayload(items, {}, {
    baseUrl: 'https://api.example.com/v1',
    model: 'gpt-4o-mini',
    apiKey: '',
    clearKey: true,
  })
  assert.equal(resClear.canTest, true)
  assert.equal(resClear.payload.clear_key, true)
  assert.equal(resClear.payload.api_key, undefined)

  const resNewKey = settingsLogic.buildAuxConnTestPayload(items, {}, {
    baseUrl: 'https://api.example.com/v1',
    model: 'gpt-4o-mini',
    apiKey: 'sk-new',
    clearKey: true,
  })
  assert.equal(resNewKey.payload.api_key, 'sk-new')
  assert.equal(resNewKey.payload.clear_key, undefined)

  // Personal translate test & models payloads propagate clear_key=true when clearing saved key.
  const userTransTestClear = translateLogic.buildUserConnectionTestPayload(null, {
    baseUrl: 'https://api.example.com/v1',
    model: 'gpt-4o-mini',
    apiKey: '',
    clearKey: true,
  })
  assert.equal(userTransTestClear.clear_key, true)
  assert.equal(userTransTestClear.api_key, undefined)

  const userTransTestKeep = translateLogic.buildUserConnectionTestPayload(null, {
    baseUrl: 'https://api.example.com/v1',
    model: 'gpt-4o-mini',
    apiKey: '',
  })
  assert.equal(userTransTestKeep.clear_key, undefined)
  assert.equal(userTransTestKeep.api_key, undefined)

  const userTransTestOverride = translateLogic.buildUserConnectionTestPayload(null, {
    baseUrl: 'https://api.example.com/v1',
    model: 'gpt-4o-mini',
    apiKey: 'sk-override',
    clearKey: true,
  })
  assert.equal(userTransTestOverride.api_key, 'sk-override')
  assert.equal(userTransTestOverride.clear_key, undefined)

  const userTransModelsClear = translateLogic.buildUserConnectionModelsPayload({
    baseUrl: 'https://api.example.com/v1',
    apiKey: '',
    clearKey: true,
  })
  assert.equal(userTransModelsClear.clear_key, true)
  assert.equal(userTransModelsClear.api_key, undefined)

  const userSpeechModelsClear = speechLogic.buildUserSpeechConnModelsPayload({
    baseUrl: 'https://api.example.com/v1',
    apiKey: '',
    clearKey: true,
  })
  assert.equal(userSpeechModelsClear.clear_key, true)
  assert.equal(userSpeechModelsClear.api_key, undefined)

  const userSpeechModelsOverride = speechLogic.buildUserSpeechConnModelsPayload({
    baseUrl: 'https://api.example.com/v1',
    apiKey: 'sk-speech-new',
    clearKey: true,
  })
  assert.equal(userSpeechModelsOverride.api_key, 'sk-speech-new')
  assert.equal(userSpeechModelsOverride.clear_key, undefined)

  // Settings.tsx wires all personal test and fetch-models callbacks through the clear_key-aware helpers.
  assert.ok(settingsSrc.includes('buildUserConnectionTestPayload(config, val)'))
  assert.ok(settingsSrc.includes('buildUserConnectionModelsPayload(val)'))
  assert.ok(settingsSrc.includes('buildUserSpeechConnTestPayload(val)'))
  assert.ok(settingsSrc.includes('buildUserSpeechConnModelsPayload(val)'))
}

// A44 & A45: Invite note has maxLength=120, accurate visibility hint, and InvitesPanel shows used_by_username / used_at.
{
  assert.ok(adminSrc.includes('id="inv-note" className="input" maxLength={120}'))
  assert.ok(adminSrc.includes('admin.invites.col.usedBy'))
  assert.ok(adminSrc.includes('inv.used_by_username'))
  i18n.setLang('zh-CN')
  const zhHint = i18n.t('admin.inviteNoteHint')
  assert.ok(zhHint.includes('邀请列表') && zhHint.includes('120'))
  i18n.setLang('en')
  const enHint = i18n.t('admin.inviteNoteHint')
  assert.ok(enHint.includes('invite list') && enHint.includes('120'))
}

// S12: Settings About section includes quick start, host requirements, FAQ, and changelog links;
// UpdateNotice links to changelog.
{
  const zhLinks = docLinks.corralDocLinks('zh-CN')
  assert.ok(zhLinks.quickStart.includes('README.zh-CN.md'))
  assert.ok(zhLinks.hostRequirements.includes('docs/zh-CN/hosts.md'))
  assert.ok(zhLinks.faq.includes('docs/zh-CN/operations.md'))
  assert.equal(zhLinks.changelog, docLinks.CORRAL_CHANGELOG_ZH_URL)
  assert.ok(zhLinks.changelog.endsWith('/CHANGELOG.zh-CN.md'))
  assert.equal(docLinks.corralChangelogUrl('zh-CN'), docLinks.CORRAL_CHANGELOG_ZH_URL)
  assert.equal(docLinks.corralChangelogUrl('zh'), docLinks.CORRAL_CHANGELOG_ZH_URL)

  const enLinks = docLinks.corralDocLinks('en')
  assert.ok(enLinks.quickStart.includes('README.md#getting-started'))
  assert.ok(enLinks.hostRequirements.includes('docs/hosts.md'))
  assert.ok(enLinks.faq.includes('docs/operations.md'))
  assert.equal(enLinks.changelog, docLinks.CORRAL_CHANGELOG_URL)
  assert.equal(docLinks.corralChangelogUrl('en'), docLinks.CORRAL_CHANGELOG_URL)

  assert.ok(settingsSrc.includes('settings.about.quickStart'))
  assert.ok(settingsSrc.includes('settings.about.hostReqs'))
  assert.ok(settingsSrc.includes('settings.about.faq'))
  assert.ok(settingsSrc.includes('settings.about.changelog'))
  assert.ok(settingsSrc.includes('corralDocLinks(getLang())'))
  assert.ok(
    (settingsSrc.match(/subscribeLang\(\(\) => setLangState\(getLang\(\)\)\)/g) ?? []).length >= 2,
    'SettingsWorkbench and SettingsPage must subscribe to cross-tab language changes',
  )
  assert.ok(appSrc.includes('href: () => corralChangelogUrl(getLang())'))
  assert.ok(appSrc.includes("label: () => t('app.changelog')"))
}

console.log('test-admin-ux12: ok')
