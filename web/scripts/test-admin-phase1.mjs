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

// Stub localStorage / window for i18n.ts in Node.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
globalThis.navigator = { language: 'zh-CN' }
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const pageTextUrl = loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl })
const pageText = await import(pageTextUrl)

// 1. Date range bounds: inclusive end day [from 00:00:00, to+1d 00:00:00).
{
  const b = pageText.dateRangeBounds('2026-12-01', '2026-12-01')
  assert.equal(b.to - b.from, 86400)
  const expectedStart = Math.floor(new Date(2026, 11, 1, 0, 0, 0, 0).getTime() / 1000)
  assert.equal(b.from, expectedStart)
  assert.deepEqual(pageText.dateRangeBounds('', ''), { from: 0, to: 0 })
  assert.equal(pageText.dateRangeBounds('2026-12-01', '').to, 0)
  assert.equal(pageText.dateRangeBounds('', '2026-12-01').from, 0)
}

// 2. Audit export filenames carry date.
{
  const now = new Date(2026, 11, 1, 12, 0, 0)
  assert.equal(pageText.auditExportFilename('', '', now), 'corral-audit-2026-12-01.csv')
  assert.equal(pageText.auditExportFilename('2026-11-01', '2026-11-30', now), 'corral-audit-2026-11-01_2026-11-30.csv')
  assert.equal(pageText.auditExportFilename('2026-11-15', '2026-11-15', now), 'corral-audit-2026-11-15.csv')
  assert.equal(pageText.auditExportFilename('2026-11-01', '', now), 'corral-audit-from-2026-11-01.csv')
  assert.equal(pageText.auditExportFilename('', '2026-11-30', now), 'corral-audit-to-2026-11-30.csv')
}

// 3. Session persistence labels & shortDateTime.
{
  assert.equal(pageText.sessionModeKey('none'), 'admin.sessions.mode.none')
  assert.equal(pageText.sessionModeKey('tmux'), 'admin.sessions.mode.tmux')
  assert.equal(pageText.sessionModeKey('herdr'), 'admin.sessions.mode.herdr')
  assert.equal(pageText.shortDateTime(0), '—')
  const tsVal = Math.floor(new Date(2026, 11, 1, 9, 5, 0).getTime() / 1000)
  assert.equal(pageText.shortDateTime(tsVal, new Date(2026, 11, 1).getTime()), '12-01 09:05')
  assert.equal(pageText.shortDateTime(tsVal, new Date(2025, 11, 1).getTime()), '2026-12-01 09:05')
}

// 4. Both zh-CN and en translations exist for admin phase 1 keys.
{
  const requiredKeys = [
    'term.ended.admin',
    'error.bad_invite',
    'error.invite_not_active',
    'admin.logoutAll',
    'admin.sessions.title',
    'admin.sessions.end',
    'admin.invites.title',
    'admin.invites.revoke',
    'audit.fromDate',
    'audit.toDate',
    'audit.export',
    'audit.exportTruncated',
    'auditAction.session.admin_end',
    'auditAction.invite.revoke',
    'auditAction.user.logout_all',
    'auditAction.admin.audit_export',
  ]
  i18n.setLang('zh-CN')
  for (const k of requiredKeys) {
    assert.ok(i18n.hasKey(k), `missing zh-CN key ${k}`)
  }
  assert.ok(i18n.t('term.ended.admin').includes('管理员结束了这个会话'))
  assert.ok(i18n.t('error.bad_invite').includes('邀请已失效'))
  assert.equal(pageText.auditAction('session.admin_end'), '管理员结束会话')
  assert.equal(pageText.auditAction('invite.revoke'), '撤销邀请链接')
  assert.equal(pageText.auditAction('user.logout_all'), '退出所有设备')
  assert.equal(pageText.auditAction('admin.audit_export'), '导出审计日志')

  i18n.setLang('en')
  for (const k of requiredKeys) {
    assert.ok(i18n.hasKey(k), `missing en key ${k}`)
  }
  assert.ok(i18n.t('term.ended.admin').toLowerCase().includes('administrator'))
}

// 5. CSS layout invariants for 390 / 820 / 1180 / desktop & 44px touch targets.
{
  const css = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  assert.ok(css.includes('.admin-table { display: none; }'), 'phone hides admin-table')
  assert.ok(css.includes('.admin-cards { display: flex; }'), 'phone shows admin-cards')
  assert.ok(css.includes('.admin-card-actions .btn { min-height: 44px; min-width: 44px; }'), 'card action button >= 44px')
  assert.ok(css.includes('.admin-row-btn { min-height: 44px; min-width: 44px;'), 'touch row button >= 44px')
  assert.ok(css.includes('table-layout: fixed'), 'admin table uses fixed layout to prevent overflow')
}

console.log('admin phase 1: all tests passed')
