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

// Stub localStorage / window for i18n.ts in Node.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const pageTextUrl = loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl })
const pageText = await import(pageTextUrl)

// 1. Deleted-user audit label never conflates with live/recreated users.
{
  i18n.setLang('zh-CN')
  assert.equal(pageText.auditUserLabel({ username: 'bob', user_deleted: false }), 'bob')
  assert.equal(pageText.auditUserLabel({ username: 'bob', user_deleted: true }), '已删除的用户（bob）')
  assert.equal(pageText.auditUserLabel({ username: '', user_deleted: false }), '—')

  i18n.setLang('en')
  assert.equal(pageText.auditUserLabel({ username: 'bob', user_deleted: false }), 'bob')
  assert.equal(pageText.auditUserLabel({ username: 'bob', user_deleted: true }), 'Deleted user (bob)')
}

// 2. Login methods text (password, SSO, both).
{
  i18n.setLang('zh-CN')
  assert.equal(pageText.userAuthMethodsText({ has_password: true, sso: [] }), '密码')
  assert.equal(pageText.userAuthMethodsText({ has_password: false, sso: [{}] }), '单点登录')
  assert.equal(pageText.userAuthMethodsText({ has_password: true, sso: [{}] }), '密码、单点登录')

  i18n.setLang('en')
  assert.equal(pageText.userAuthMethodsText({ has_password: true, sso: [] }), 'Password')
  assert.equal(pageText.userAuthMethodsText({ has_password: false, sso: [{}] }), 'Single sign-on')
  assert.equal(pageText.userAuthMethodsText({ has_password: true, sso: [{}] }), 'Password, Single sign-on')
}

// 3. Policy timeout duration formatting.
{
  i18n.setLang('zh-CN')
  assert.equal(pageText.formatPolicyDuration(7 * 86400), '7 天')
  assert.equal(pageText.formatPolicyDuration(30 * 86400), '30 天')
  assert.equal(pageText.formatPolicyDuration(86400 + 3 * 3600), '1 天 3 小时')
  assert.equal(pageText.formatPolicyDuration(12 * 3600), '12 小时')
  assert.equal(pageText.formatPolicyDuration(30 * 60), '30 分钟')
  assert.equal(pageText.formatPolicyDuration(45), '45 秒')

  i18n.setLang('en')
  assert.equal(pageText.formatPolicyDuration(7 * 86400), '7 d')
  assert.equal(pageText.formatPolicyDuration(30 * 86400), '30 d')
  assert.equal(pageText.formatPolicyDuration(12 * 3600), '12 h')
}

// 4. Both zh-CN and en translations exist for all admin phase 2 keys.
{
  const requiredKeys = [
    'error.mfa_required',
    'error.admin_totp_required',
    'error.saved_password_forbidden',
    'error.cannot_delete_self',
    'error.user_not_disabled',
    'audit.deletedUser',
    'auditAction.admin.user.delete',
    'auditAction.admin.security_policy',
    'admin.detail.title',
    'admin.detail.status',
    'admin.detail.loginMethods',
    'admin.detail.twoStep',
    'admin.detail.lastLogin',
    'admin.detail.lastLoginIP',
    'admin.detail.hosts',
    'admin.detail.onlineSessions',
    'admin.detail.recentAudit',
    'admin.detail.viewAllAudit',
    'admin.delete',
    'admin.deleteTitle',
    'admin.deleteTypeLabel',
    'admin.deleteConfirm',
    'admin.deleteRemoteSessionsNote',
    'admin.deleteDone',
    'admin.deleteDoneRecordingsFailed',
    'auditKey.recordings_failed',
    'auditKey.failed_recording_paths',
    'auditKey.connections_disconnected',
    'admin.security.title',
    'admin.security.requireTotp',
    'admin.security.requireTotpDesc',
    'admin.security.requireTotpUnsetCount',
    'admin.security.requireTotpSelfNeed',
    'admin.security.forbidPw',
    'admin.security.forbidPwConfirmTitle',
    'admin.security.forbidPwJumpTitle',
    'admin.security.timeoutsTitle',
    'admin.security.timeoutsManaged',
    'admin.security.timeoutsPartialLocked',
    'admin.security.timeoutsLocked',
    'admin.security.timeoutsOpenSettings',
    'totp.requiredTitle',
    'totp.requiredIntro',
    'totp.requiredByAdmin',
    'totp.continueApp',
    'host.savedPasswordForbiddenHint',
  ]
  i18n.setLang('zh-CN')
  for (const k of requiredKeys) {
    assert.ok(i18n.hasKey(k), `missing zh-CN key ${k}`)
  }
  assert.equal(i18n.hasKey('admin.security.envReadonly'), false, 'outdated admin.security.envReadonly key must be removed (zh-CN)')
  assert.equal(pageText.auditAction('admin.user.delete'), '删除用户')
  assert.equal(pageText.auditAction('admin.security_policy'), '修改安全策略')

  i18n.setLang('en')
  for (const k of requiredKeys) {
    assert.ok(i18n.hasKey(k), `missing en key ${k}`)
  }
  assert.equal(i18n.hasKey('admin.security.envReadonly'), false, 'outdated admin.security.envReadonly key must be removed (en)')
  assert.equal(pageText.auditAction('admin.user.delete'), 'Deleted user')
  assert.equal(pageText.auditAction('admin.security_policy'), 'Updated security policy')
}

// 5. Responsive CSS & touch target checks across phone (390), tablet (820/1180), desktop (1440).
{
  const css = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  assert.ok(css.includes('.desk-aside.admin-user-aside { width: 380px; max-width: 44%; }'), 'aside caps width to avoid horizontal overflow')
  assert.ok(css.includes('.admin-security-item { flex-direction: column; align-items: stretch; gap: 12px; }'), 'security policy stacks vertically on phone')
  assert.ok(css.includes('.admin-security-seg > button { flex: 1 1 0; min-height: 44px; min-width: 44px; }'), 'security policy toggles >= 44px on phone')
  assert.ok(css.includes('.admin-delete-dialog .dialog-actions > .btn'), 'delete dialog buttons >= 44px on coarse')
  assert.ok(css.includes('.admin-detail-page { min-width: 0; max-width: 100%; }'), 'user detail page prevents horizontal overflow')
  assert.ok(css.includes('.page-head h1 { font-size: var(--fs-title); line-height: var(--lh-title); font-weight: 600; flex: 0 1 auto; min-width: min-content; max-width: 100%; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }'), 'page-head h1 keeps short titles unbroken on narrow screens')
  assert.ok(css.includes('.admin-detail-page .page-head h1 { flex: 1 1 0; min-width: 0; max-width: 100%; white-space: normal; overflow: visible; overflow-wrap: anywhere; }'), 'detail page title shrinks and wraps without horizontal overflow')
  assert.ok(css.includes('.admin-detail-name > span { min-width: 0; overflow-wrap: anywhere; }'), 'detail summary name wraps long unbroken strings')
  assert.ok(css.includes('.desk-aside-head h2 { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;'), 'aside drawer title truncates long display names with ellipsis')
  assert.ok(css.includes('.desk-aside-who-t { flex: 1 1 0; display: flex; flex-direction: column; min-width: 0; font-size: var(--fs-sub); line-height: var(--lh-sub); overflow-wrap: anywhere; }'), 'aside drawer username wraps without overflow')
  assert.ok(css.includes('.dialog .dialog-head h2 { font-size: var(--fs-head); line-height: var(--lh-head); min-width: 0; overflow-wrap: anywhere; }'), 'delete confirm dialog title wraps long display names')
  assert.ok(css.includes('.admin-delete-dialog .field label'), 'delete confirm dialog text wraps long usernames')
  assert.ok(css.includes('.qr { width: 184px; height: 184px;'), 'QR code fits comfortably within 390px phone viewport')
  assert.ok(css.includes('.totp-secret .link-btn') && css.includes('overflow-wrap: anywhere'), 'manual TOTP secret wraps without overflow')
}

// 6. Delete user confirmation notice, connections_disconnected audit key, and toast wording in zh-CN and en.
{
  i18n.setLang('zh-CN')
  for (const oldKey of ['auditKey.sessions_ended', 'auditKey.sessions_end_requested', 'auditKey.sessions_end_failed', 'admin.deleteItemSessions']) {
    assert.equal(i18n.hasKey(oldKey), false, `removed key ${oldKey} must not exist (zh-CN)`)
  }
  const zhRemoteNote = i18n.t('admin.deleteRemoteSessionsNote')
  assert.equal(zhRemoteNote, '该用户在主机上的 tmux、herdr 会话会保留，删除只断开 Corral 里的连接。需要时请到主机上处理。')
  assert.ok(!zhRemoteNote.includes('!') && !zhRemoteNote.includes('！'), 'zh-CN remote sessions note must not contain exclamation marks')
  const zhMsg = i18n.t('admin.deleteDoneRecordingsFailed', { name: 'bob', n: 3 })
  assert.ok(zhMsg.includes('3 个录像文件未能删除') && zhMsg.includes('审计日志'), `unexpected zh-CN toast: ${zhMsg}`)
  const zhAudit = pageText.auditDetail({ connections_disconnected: 4 })
  assert.ok(zhAudit.some((line) => line.includes('断开连接') && line.includes('4')), `unexpected zh-CN auditDetail: ${zhAudit}`)

  i18n.setLang('en')
  for (const oldKey of ['auditKey.sessions_ended', 'auditKey.sessions_end_requested', 'auditKey.sessions_end_failed', 'admin.deleteItemSessions']) {
    assert.equal(i18n.hasKey(oldKey), false, `removed key ${oldKey} must not exist (en)`)
  }
  const enRemoteNote = i18n.t('admin.deleteRemoteSessionsNote')
  assert.ok(enRemoteNote.includes('tmux') && enRemoteNote.includes('herdr') && enRemoteNote.includes('only disconnects Corral connections'), `unexpected en remote sessions note: ${enRemoteNote}`)
  assert.ok(!enRemoteNote.includes('!'), 'en remote sessions note must not contain exclamation marks')
  const enMsg = i18n.t('admin.deleteDoneRecordingsFailed', { name: 'bob', n: 3 })
  assert.ok(enMsg.includes('3 recording files') && enMsg.includes('audit log'), `unexpected en toast: ${enMsg}`)
  const enMsgOne = i18n.t('admin.deleteDoneRecordingsFailedOne', { name: 'bob' })
  assert.ok(enMsgOne.includes('1 recording file') && !enMsgOne.includes('files') && enMsgOne.includes('audit log'), `unexpected en singular toast: ${enMsgOne}`)
  const enAudit = pageText.auditDetail({ connections_disconnected: 4 })
  assert.ok(enAudit.some((line) => line.includes('Connections disconnected') && line.includes('4')), `unexpected en auditDetail: ${enAudit}`)
}

console.log('admin phase 2: all tests passed')
