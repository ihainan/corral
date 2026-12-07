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
    'error.export_busy',
    'admin.logoutAll',
    'admin.sessions.title',
    'admin.sessions.end',
    'admin.invites.title',
    'admin.invites.empty',
    'admin.invites.emptyUnused',
    'admin.invites.showAll',
    'admin.invites.showUnused',
    'admin.invites.showMore',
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
  assert.ok(i18n.t('error.export_busy').includes('已有导出在进行'))
  assert.equal(pageText.auditAction('session.admin_end'), '管理员结束会话')
  assert.equal(pageText.auditAction('invite.revoke'), '撤销邀请链接')
  assert.equal(pageText.auditAction('user.logout_all'), '退出所有设备')
  assert.equal(pageText.auditAction('admin.audit_export'), '导出审计日志')

  i18n.setLang('en')
  for (const k of requiredKeys) {
    assert.ok(i18n.hasKey(k), `missing en key ${k}`)
  }
  assert.ok(i18n.t('term.ended.admin').toLowerCase().includes('administrator'))
  assert.ok(i18n.t('error.export_busy').toLowerCase().includes('already in progress'))
}

// 5. Invite filtering & pagination (both default unused and showAll paginate 20/page).
{
  assert.equal(pageText.INVITES_PAGE_SIZE, 20)
  const sample = []
  for (let i = 0; i < 45; i++) {
    const statuses = ['expired', 'used', 'revoked', 'expired', 'used']
    const status = i === 2 || i === 17 || i === 40 ? 'unused' : statuses[i % statuses.length]
    sample.push({ id: `inv-${i}`, status })
  }

  // Default: only unused invites shown, count equals active count, no pagination button when <= 20.
  const def = pageText.sliceInvites(sample, false, 20)
  assert.equal(def.unusedCount, 3)
  assert.equal(def.items.length, 3)
  assert.ok(def.items.every((x) => x.status === 'unused'))
  assert.equal(def.hasMore, false)

  // Default: > 20 unused invites also paginate 20 at a time with hasMore.
  const manyUnused = []
  for (let i = 0; i < 30; i++) {
    manyUnused.push({ id: `u-${i}`, status: i < 25 ? 'unused' : 'expired' })
  }
  const u1 = pageText.sliceInvites(manyUnused, false, 20)
  assert.equal(u1.unusedCount, 25)
  assert.equal(u1.items.length, 20)
  assert.ok(u1.items.every((x) => x.status === 'unused'))
  assert.equal(u1.hasMore, true)
  const u2 = pageText.sliceInvites(manyUnused, false, 40)
  assert.equal(u2.unusedCount, 25)
  assert.equal(u2.items.length, 25)
  assert.ok(u2.items.every((x) => x.status === 'unused'))
  assert.equal(u2.hasMore, false)

  // Empty active invites when only history exists.
  const onlyHistory = sample.filter((x) => x.status !== 'unused')
  const emptyDef = pageText.sliceInvites(onlyHistory, false, 20)
  assert.equal(emptyDef.unusedCount, 0)
  assert.equal(emptyDef.items.length, 0)
  assert.equal(emptyDef.hasMore, false)

  // Show all: newest first, paginated 20 at a time, includes all statuses.
  const p1 = pageText.sliceInvites(sample, true, 20)
  assert.equal(p1.unusedCount, 3)
  assert.equal(p1.items.length, 20)
  assert.equal(p1.hasMore, true)
  assert.ok(p1.items.some((x) => x.status === 'expired'))
  assert.ok(p1.items.some((x) => x.status === 'used'))
  assert.ok(p1.items.some((x) => x.status === 'revoked'))

  const p2 = pageText.sliceInvites(sample, true, 40)
  assert.equal(p2.items.length, 40)
  assert.equal(p2.hasMore, true)

  const p3 = pageText.sliceInvites(sample, true, 60)
  assert.equal(p3.items.length, 45)
  assert.equal(p3.hasMore, false)
}

// 6. CSS layout & coarse-pointer 44px hit-area math (without visual bloat or overlap).
{
  const css = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  assert.ok(css.includes('.admin-table { display: none; }'), 'phone hides admin-table')
  assert.ok(css.includes('.admin-cards { display: flex; }'), 'phone shows admin-cards')
  assert.ok(css.includes('.admin-card-actions .btn { min-height: 44px; min-width: 44px; }'), 'card action button >= 44px')
  assert.ok(css.includes('table-layout: fixed'), 'admin table uses fixed layout to prevent overflow')

  function findCoarseBlock(needle) {
    const idx = css.indexOf(needle)
    assert.ok(idx >= 0, `expected ${needle} in app.css`)
    const start = css.lastIndexOf('@media (pointer: coarse)', idx)
    assert.ok(start >= 0, `expected @media (pointer: coarse) enclosing ${needle}`)
    const open = css.indexOf('{', start)
    let depth = 0
    for (let i = open; i < css.length; i++) {
      if (css[i] === '{') depth++
      else if (css[i] === '}') {
        depth--
        if (depth === 0) return css.slice(start, i + 1)
      }
    }
    assert.fail('unclosed @media block')
  }

  function parseInset(block, selector) {
    const re = new RegExp(`${selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\s*\\{[^}]*inset:\\s*(-?\\d+)px(?:\\s+(-?\\d+)px)?`)
    const m = re.exec(block)
    assert.ok(m, `expected inset on ${selector}`)
    const v = Number(m[1])
    const h = Number(m[2] ?? m[1])
    return { v, h }
  }

  // .desk-btn: border-box 36px (padding-box 34px) under @media (pointer: coarse).
  const deskBlock = findCoarseBlock('.desk-btn::after')
  assert.match(deskBlock, /\.page\.page-desk\s*\{[^}]*--h-btn:\s*36px/)
  assert.match(deskBlock, /\.desk-btn\s*\{[^}]*position:\s*relative;[^}]*min-width:\s*44px/)
  const deskInset = parseInset(deskBlock, '.desk-btn::after')
  const deskHitH = 34 - 2 * deskInset.v
  const deskOutwardX = -(deskInset.h + 1) // 1px border -> 0px outward horizontal spill
  assert.ok(deskHitH >= 44, `expected .desk-btn coarse hit height >= 44px, got ${deskHitH}`)
  assert.ok(deskOutwardX <= 0, `expected .desk-btn horizontal spill <= 0px (no overlap with gap: 8px), got ${deskOutwardX}`)

  // .admin-row-btn: visual border-box 28px (padding-box 26px) inside 44px coarse row.
  const rowBlock = findCoarseBlock('.admin-row-btn::after')
  assert.match(rowBlock, /\.admin-table td\s*\{[^}]*height:\s*44px/)
  assert.match(rowBlock, /\.admin-row-btn\s*\{[^}]*min-width:\s*44px/)
  const rowInset = parseInset(rowBlock, '.admin-row-btn::after')
  const rowHitH = 26 - 2 * rowInset.v
  const rowOutwardY = -(rowInset.v + 1) // beyond 1px border
  const rowOutwardX = -(rowInset.h + 1)
  assert.ok(rowHitH >= 44, `expected .admin-row-btn coarse hit height >= 44px, got ${rowHitH}`)
  assert.ok(rowOutwardY <= 8, `expected .admin-row-btn vertical spill <= 8px (inside 44px row), got ${rowOutwardY}`)
  assert.ok(rowOutwardX <= 0, `expected .admin-row-btn horizontal spill <= 0px, got ${rowOutwardX}`)
}

console.log('admin phase 1: all tests passed')
