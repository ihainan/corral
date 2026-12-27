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

// Stub browser globals for i18n.ts in Node.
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

const adminSrc = readFileSync(fileURLToPath(new URL('../src/pages/Admin.tsx', import.meta.url)), 'utf8')
const adminPhase2Src = readFileSync(fileURLToPath(new URL('../src/pages/AdminPhase2.tsx', import.meta.url)), 'utf8')
const adminSysSrc = readFileSync(fileURLToPath(new URL('../src/pages/AdminSystemSettings.tsx', import.meta.url)), 'utf8')

// Item 004: Admin end-session confirmation copy shows remote session name,
// warns that programs exit unrecoverably, warns about shared host account on
// default herdr session, and uses exact confirm button verbs.
{
  i18n.setLang('zh-CN')
  const tmux = pageText.adminEndSessionCopy({
    username: 'bob',
    user_display_name: 'Bob',
    host_name: 'gpu-1',
    persistence: 'tmux',
    mux_session: 'work',
  })
  assert.ok(tmux.title.includes('work') && tmux.title.includes('tmux'))
  assert.ok(tmux.body.includes('work') && tmux.body.includes('gpu-1') && tmux.body.includes('其中的程序都会退出，无法恢复'))
  assert.equal(tmux.confirmLabel, '结束 tmux 会话')
  assert.equal(pageText.adminSessionModeText({ persistence: 'tmux', mux_session: 'work' }), 'tmux · work')

  const herdrDef = pageText.adminEndSessionCopy({
    username: 'bob',
    host_name: 'gpu-1',
    persistence: 'herdr',
    mux_session: '',
  })
  assert.ok(herdrDef.title.includes('herdr 默认会话'))
  assert.ok(herdrDef.body.includes('同一主机账户下的其他 Corral 用户也会受影响') && herdrDef.body.includes('其中的程序都会退出，无法恢复'))
  assert.equal(herdrDef.confirmLabel, '停止 herdr 会话')
  assert.equal(pageText.adminSessionModeText({ persistence: 'herdr', mux_session: '' }), 'herdr · 默认会话')
  assert.equal(pageText.adminSessionModeText({ persistence: 'herdr', mux_session: 'default' }), 'herdr · 默认会话')
  assert.equal(pageText.adminSessionModeText({ persistence: 'herdr', mux_session: '3' }), 'herdr · 会话 3')
  assert.equal(pageText.adminSessionModeText({ persistence: 'tmux', mux_session: 'default' }), 'tmux · default')
  assert.equal(pageText.adminSessionModeText({ persistence: 'tmux', mux_session: '0' }), 'tmux · 0')

  const herdrNamed = pageText.adminEndSessionCopy({
    username: 'bob',
    host_name: 'gpu-1',
    persistence: 'herdr',
    mux_session: 'lab',
  })
  assert.ok(herdrNamed.title.includes('lab') && herdrNamed.body.includes('lab'))
  assert.ok(!herdrNamed.body.includes('同一主机账户下的其他 Corral 用户也会受影响'))
  assert.equal(herdrNamed.confirmLabel, '停止 herdr 会话')
  assert.equal(pageText.adminSessionModeText({ persistence: 'herdr', mux_session: 'lab' }), 'herdr · lab')

  const plain = pageText.adminEndSessionCopy({
    username: 'bob',
    host_name: 'gpu-1',
    persistence: 'none',
  })
  assert.ok(plain.body.includes('普通终端') && plain.body.includes('其中的程序都会退出，无法恢复'))
  assert.equal(plain.confirmLabel, '结束会话')

  i18n.setLang('en')
  const tmuxEn = pageText.adminEndSessionCopy({
    username: 'bob',
    host_name: 'gpu-1',
    persistence: 'tmux',
    mux_session: 'work',
  })
  assert.ok(tmuxEn.body.includes('work') && tmuxEn.body.includes('cannot be recovered'))
  assert.equal(tmuxEn.confirmLabel, 'End tmux session')

  const herdrDefEn = pageText.adminEndSessionCopy({
    username: 'bob',
    host_name: 'gpu-1',
    persistence: 'herdr',
    mux_session: 'default',
  })
  assert.ok(herdrDefEn.body.includes('same host account') && herdrDefEn.body.includes('cannot be recovered'))
  assert.equal(herdrDefEn.confirmLabel, 'Stop herdr session')

  assert.ok(adminSrc.includes('adminEndSessionCopy(s)'), 'Admin.tsx uses adminEndSessionCopy')
  assert.ok(adminPhase2Src.includes('adminEndSessionCopy(s)'), 'AdminPhase2.tsx uses adminEndSessionCopy')
}

// Item 009: Inline reset and dialog reset are deferred into Save / Discard,
// and modal dialogs explicitly label immediate save behavior.
{
  i18n.setLang('zh-CN')
  const items = [
    { key: 'recording_days', env: 'CORRAL_RECORDING_DAYS', group: 'storage', type: 'int', unit: 'days', value: 90, default_value: 30, min: 1, max: 3650, source: 'db', locked: false },
    { key: 'upload_max_mb', env: 'CORRAL_UPLOAD_MAX_MB', group: 'storage', type: 'int', unit: 'mb', value: 100, default_value: 100, min: 1, max: 10240, source: 'db', locked: false },
    { key: 'aux_llm_thought_default_mode', env: 'CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE', group: 'aux_llm', type: 'enum', options: ['translate', 'summarize'], value: 'summarize', default_value: 'translate', source: 'db', locked: false },
  ]
  const draft = {
    ...settingsLogic.draftFromSettings(items),
    recording_days: settingsLogic.draftValueFromDefault(items[0]),
  }
  assert.equal(draft.recording_days, '30')

  // Queuing a reset puts key in resetKeys + dirtyKeys, NOT values (even when DB value == default).
  const resets = new Set(['recording_days', 'upload_max_mb'])
  const pending = settingsLogic.collectPageSettingsChanges(items, draft, resets)
  assert.deepEqual(pending.resetKeys, ['recording_days', 'upload_max_mb'])
  assert.deepEqual(pending.dirtyKeys, ['recording_days', 'upload_max_mb'])
  assert.deepEqual(pending.values, {})

  // Dialog defaults reset also queues locally in resetKeys.
  const dlgRes = settingsLogic.buildAuxThoughtDefaultsSavePayload(
    items,
    { enabled: false, mode: 'translate', lang: 'zh-CN' },
    new Set(['aux_llm_thought_default_mode']),
  )
  assert.deepEqual(dlgRes.resetKeys, ['aux_llm_thought_default_mode'])
  assert.deepEqual(dlgRes.values, {})

  // Custom expanded collapses when queued default matches a preset.
  const collapsed = settingsLogic.syncCustomExpandedOnDefault({ recording_days: true }, items[0])
  assert.equal(collapsed.recording_days, undefined)

  // Source wiring: inline reset queues via handleQueueReset; modals label immediate save.
  assert.ok(adminSysSrc.includes('handleQueueReset'), 'inline reset queues into save bar')
  assert.ok(!adminSysSrc.includes('const handleReset = async'), 'no immediate inline handleReset bypassing save bar')
  assert.ok(adminSysSrc.includes('admin.sysSettings.saveImmediate') && adminSysSrc.includes('admin.sysSettings.dialogImmediateNote'), 'modal dialogs label immediate save')
}

// Item 038: Users table separates Status (Active/Disabled) from Sign-in method,
// and normalizes empty sessions count to '—'.
{
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('admin.detail.statusEnabled'), '正常')
  assert.equal(i18n.t('admin.detail.statusDisabled'), '已停用')
  assert.equal(pageText.userSignInSummary({ has_password: true, totp: false, sso: [] }), '密码登录')
  assert.equal(pageText.userSignInSummary({ has_password: true, totp: true, sso: [] }), '密码登录 · 两步验证')
  assert.equal(pageText.userSignInSummary({ has_password: false, totp: false, sso: [{}] }), '仅 SSO')
  assert.equal(pageText.userSignInSummary({ has_password: true, totp: true, sso: [{}] }), '密码 · SSO · 两步验证')

  i18n.setLang('en')
  assert.equal(i18n.t('admin.detail.statusEnabled'), 'Active')
  assert.equal(pageText.userSignInSummary({ has_password: true, totp: true, sso: [] }), 'Password · Two-step')

  assert.ok(adminSrc.includes("const cols = ['user', 'role', 'state', 'signIn', 'sessions', 'active', 'created']"), 'Users table has separate state and signIn columns')
  assert.ok(adminSrc.includes("u.open_sessions > 0 ? u.open_sessions : '—'"), 'Users table uses — for zero open sessions')
}

// Item 040: Modified row marking, expandable save bar summary, unified Locked
// badge, and removal of contradictory inline "Default: On/Off" notes.
{
  i18n.setLang('zh-CN')
  const recItem = {
    key: 'recording',
    env: 'CORRAL_RECORDING',
    group: 'storage',
    type: 'bool',
    value: true,
    default_value: false,
    source: 'db',
    locked: false,
  }
  const lockedItem = {
    key: 'code_server',
    env: 'CORRAL_CODE_SERVER',
    group: 'features',
    type: 'bool',
    value: false,
    default_value: true,
    source: 'env',
    locked: true,
    lock_reason: 'env',
  }

  const editSummary = settingsLogic.describePendingSettingChange(recItem, false, false)
  assert.equal(editSummary.isReset, false)
  assert.ok(editSummary.summary.includes('开启') && editSummary.summary.includes('关闭') && editSummary.summary.includes('→'))

  const resetSummary = settingsLogic.describePendingSettingChange(recItem, false, true)
  assert.equal(resetSummary.isReset, true)
  assert.ok(resetSummary.summary.includes('恢复默认') && resetSummary.summary.includes('关闭'))

  assert.ok(settingsLogic.settingLockTooltip(lockedItem).includes('CORRAL_CODE_SERVER'))
  assert.ok(settingsLogic.settingInfoDetails(recItem).some((l) => l.includes('内置默认值：关闭')), 'unlocked overridden setting keeps default in InfoTip')
  assert.equal(settingsLogic.settingInfoDetails(lockedItem).some((l) => l.includes('内置默认值')), false, 'locked setting does not show contradictory default')

  assert.ok(adminSysSrc.includes('admin-sys-savebar-list') && adminSysSrc.includes('dirtyListOpen'), 'save bar expands to list modified settings')
  assert.ok(adminSysSrc.includes('admin.sysSettings.modifiedBadge') && adminSysSrc.includes('is-dirty'), 'modified rows are highlighted and badged')
  assert.ok(adminSysSrc.includes('<LockedBadge') && !adminSysSrc.includes('>CORRAL_WEBHOOK_PREFIXES<'), 'locked badges are unified without raw env badge text')
  assert.equal(adminSysSrc.includes('admin-sys-default-note'), false, 'contradictory inline default note removed from system settings rows')
}

// Item 045: Invite header count matches the active filter view.
{
  i18n.setLang('zh-CN')
  assert.equal(pageText.inviteCountBadgeText(false, 0, 0), '未使用 0 个')
  assert.equal(pageText.inviteCountBadgeText(false, 3, 3), '未使用 3 个')
  assert.equal(pageText.inviteCountBadgeText(true, 5, 0), '共 5 个（未使用 0 个）')
  assert.equal(pageText.inviteCountBadgeText(true, 5, null), '共 5 个')
  assert.equal(pageText.inviteCountBadgeText(true, null, 0), null)

  i18n.setLang('en')
  assert.equal(pageText.inviteCountBadgeText(false, 2, 2), '2 unused')
  assert.equal(pageText.inviteCountBadgeText(true, 5, 0), '5 total (0 unused)')
  assert.ok(adminSrc.includes('inviteCountBadgeText('), 'InvitesPanel uses inviteCountBadgeText')
}

// Item 046: Two-step policy count copy accurately says enabled (not active)
// users, and self-enable hint links directly to Account settings.
{
  i18n.setLang('zh-CN')
  assert.ok(i18n.t('admin.security.requireTotpUnsetCount', { n: 70 }).includes('未停用的用户'))
  assert.equal(i18n.t('admin.security.requireTotpUnsetCount', { n: 70 }).includes('活跃用户'), false)
  assert.equal(i18n.t('admin.security.requireTotpAllSet').includes('活跃用户'), false)

  i18n.setLang('en')
  assert.ok(i18n.t('admin.security.requireTotpUnsetCount', { n: 70 }).includes('enabled password-capable users'))
  assert.equal(i18n.t('admin.security.requireTotpUnsetCount', { n: 70 }).includes('active users'), false)

  assert.ok(adminPhase2Src.includes('href="/settings/account"'), 'self-enable TOTP hint links to /settings/account')
}

// Item 088: User pagination (20 per page + Show all), top-level tabs for
// Users / Online sessions / Invites, and dismissible migration notices.
{
  assert.equal(pageText.USERS_PAGE_SIZE, 20)
  const many = Array.from({ length: 75 }, (_, i) => ({ id: i + 1 }))
  const p1 = pageText.sliceUsers(many, 20)
  assert.equal(p1.items.length, 20)
  assert.equal(p1.hasMore, true)
  assert.equal(p1.total, 75)
  const p2 = pageText.sliceUsers(many, 40)
  assert.equal(p2.items.length, 40)
  assert.equal(p2.hasMore, true)
  const all = pageText.sliceUsers(many, 75)
  assert.equal(all.items.length, 75)
  assert.equal(all.hasMore, false)

  assert.ok(adminSrc.includes('role="tablist"') && adminSrc.includes("id: 'sessions'") && adminSrc.includes("id: 'invites'"), 'AdminUsersPage provides top-level tabs')
  assert.ok(adminSrc.includes('admin.users.showAll') && adminSrc.includes('sliceUsers('), 'AdminUsersPage paginates users with Show more / Show all')
  assert.ok(adminSrc.includes('admin-policy-inline') && adminSrc.includes('/admin/settings#features') && adminSrc.includes('/admin/settings#security') && !adminSrc.includes('SecurityPolicyMovedLink'), 'redundant migration banners collapsed into compact inline status links')
}

// Item 102: Audit actions fully translated, unknown action fallback, English
// past tense, Chinese button-aligned verbs, localized detail keys & enum
// values, hidden internal start tick, and raw data disclosure.
{
  i18n.setLang('zh-CN')
  const newlyTranslated = [
    'push.webhook.save',
    'push.webhook.delete',
    'convo.quota_refresh',
    'convo.rewind',
    'convo.box_draft',
    'convo.panel',
    'convo.panel_screen',
    'conversation.side',
    'host.install_herdr',
  ]
  for (const act of newlyTranslated) {
    const label = pageText.auditAction(act)
    assert.notEqual(label, act, `zh-CN auditAction(${act}) must be translated`)
    assert.notEqual(label, '其他操作', `zh-CN auditAction(${act}) must have dedicated translation`)
  }
  assert.equal(pageText.auditAction('nonexistent.future_action'), '其他操作')
  assert.equal(pageText.auditAction('host.create'), '添加主机')
  assert.equal(pageText.auditAction('credential.create'), '添加密钥')
  assert.equal(pageText.auditAction('convo.send_now'), '智能体：打断并发送')

  const zhDetails = pageText.auditDetail({
    outcome: 'looked',
    state: 'closed',
    kind: 'tmux',
    start: 36779577,
    mode: 'import',
    role: 'admin',
  }, true)
  assert.ok(zhDetails.includes('结果：已查看'), `expected localized outcome, got ${zhDetails}`)
  assert.ok(zhDetails.includes('状态：已关闭'), `expected localized state, got ${zhDetails}`)
  assert.ok(zhDetails.includes('类型：tmux 会话'), `expected localized kind, got ${zhDetails}`)
  assert.ok(zhDetails.includes('方式：导入私钥'), `expected localized mode, got ${zhDetails}`)
  assert.ok(zhDetails.includes('角色：管理员'), `expected localized role, got ${zhDetails}`)
  assert.equal(zhDetails.some((l) => l.includes('36779577') || l.startsWith('start')), false, 'internal start tick hidden from human-readable detail')

  const raw = pageText.auditRawText({ action: 'convo.screen', target: 'gpu-1', detail: { start: 36779577, outcome: 'looked' } })
  assert.ok(raw.includes('action: convo.screen') && raw.includes('36779577'))

  i18n.setLang('en')
  for (const act of newlyTranslated) {
    const label = pageText.auditAction(act)
    assert.notEqual(label, act, `en auditAction(${act}) must be translated`)
    assert.notEqual(label, 'Other action', `en auditAction(${act}) must have dedicated translation`)
  }
  assert.equal(pageText.auditAction('nonexistent.future_action'), 'Other action')
  assert.equal(pageText.auditAction('logout'), 'Signed out')
  assert.equal(pageText.auditAction('host.delete'), 'Deleted host')
  assert.equal(pageText.auditAction('host.create'), 'Added host')
  assert.equal(pageText.auditAction('credential.create'), 'Added key')

  const enDetails = pageText.auditDetail({ outcome: 'typed', state: 'closed', kind: 'tmux' }, true)
  assert.ok(enDetails.includes('outcome: sent input'))
  assert.ok(enDetails.includes('state: closed'))
  assert.ok(enDetails.includes('type: tmux session'))

  assert.ok(adminSrc.includes('audit.showRaw') && adminSrc.includes('auditRawText('), 'AdminAuditPage renders raw data disclosure')
  assert.equal(adminSrc.includes("`（${e.action}）`"), false, 'AdminAuditPage drawer does not append raw action key to action row')
}

console.log('admin ux fixes (004, 009, 038, 040, 045, 046, 088, 102): all tests passed')
