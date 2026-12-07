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
const tokensLogicUrl = loadTs('../src/pages/tokensLogic.ts', { '../i18n': i18nUrl })
const tokensLogic = await import(tokensLogicUrl)
const settingsNavUrl = loadTs('../src/pages/settingsNav.ts', { '../i18n': i18nUrl })
const settingsNav = await import(settingsNavUrl)
const pageTextUrl = loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl })
const adminSettingsUrl = loadTs('../src/pages/adminSettingsLogic.ts', { '../i18n': i18nUrl, './pageText': pageTextUrl })
const adminSettings = await import(adminSettingsUrl)

// 1. Token name validation matches backend rules (1..64 runes, no control chars).
{
  assert.deepEqual(tokensLogic.validateTokenName(''), { ok: false, errorKey: 'tokens.nameEmpty' })
  assert.deepEqual(tokensLogic.validateTokenName('   '), { ok: false, errorKey: 'tokens.nameEmpty' })
  assert.deepEqual(tokensLogic.validateTokenName('  CI 巡检  '), { ok: true, value: 'CI 巡检' })
  assert.deepEqual(tokensLogic.validateTokenName('a'.repeat(64)), { ok: true, value: 'a'.repeat(64) })
  assert.deepEqual(tokensLogic.validateTokenName('a'.repeat(65)), { ok: false, errorKey: 'tokens.nameTooLong' })
  assert.deepEqual(tokensLogic.validateTokenName('bad\nname'), { ok: false, errorKey: 'tokens.nameInvalid' })
}

// 2. Expiry options and active limit (max 20 active tokens per user, global disable gate).
{
  assert.deepEqual([...tokensLogic.TOKEN_EXPIRY_OPTIONS], [30, 90, 365, 0])
  assert.equal(tokensLogic.isValidExpiryDays(30), true)
  assert.equal(tokensLogic.isValidExpiryDays(90), true)
  assert.equal(tokensLogic.isValidExpiryDays(365), true)
  assert.equal(tokensLogic.isValidExpiryDays(0), true)
  assert.equal(tokensLogic.isValidExpiryDays(7), false)

  const nineteenActive = Array.from({ length: 19 }, () => ({ status: 'active' }))
  const twentyActive = Array.from({ length: 20 }, () => ({ status: 'active' }))
  const mixed = [...nineteenActive, { status: 'revoked' }, { status: 'expired' }]

  assert.equal(tokensLogic.countActiveTokens(mixed), 19)
  assert.deepEqual(tokensLogic.canCreateToken(mixed, true), { ok: true })
  assert.deepEqual(tokensLogic.canCreateToken(twentyActive, true), { ok: false, reasonKey: 'tokens.limitReached' })
  assert.deepEqual(tokensLogic.canCreateToken(nineteenActive, false), { ok: false, reasonKey: 'tokens.disabledNotice' })
}

// 3. Admin token filtering (active only vs all).
{
  const list = [
    { id: 1, status: 'active' },
    { id: 2, status: 'revoked' },
    { id: 3, status: 'expired' },
  ]
  assert.deepEqual(tokensLogic.filterAdminTokens(list, false).map((x) => x.id), [1])
  assert.deepEqual(tokensLogic.filterAdminTokens(list, true).map((x) => x.id), [1, 2, 3])
}

// 4. Settings navigation recognizes /settings/account/tokens and search finds it.
{
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/account/tokens'), { cat: 'account', sub: 'tokens' })
  assert.equal(settingsNav.buildSettingsPath('account', 'tokens'), '/settings/account/tokens')

  i18n.setLang('zh-CN')
  const zhRes = settingsNav.filterSettingsNav({ query: '访问令牌', isAdmin: false, hasRecordings: false })
  assert.ok(zhRes.items.some((it) => it.cat === 'account' && it.sub === 'tokens' && it.id === 'accessTokens'))

  i18n.setLang('en')
  const enRes = settingsNav.filterSettingsNav({ query: 'corralctl', isAdmin: false, hasRecordings: false })
  assert.ok(enRes.items.some((it) => it.cat === 'account' && it.sub === 'tokens' && it.id === 'accessTokens'))
}

// 5. Admin system settings includes personal_access_tokens in security group with i18n labels.
{
  const grouped = adminSettings.groupSettings([
    {
      key: 'personal_access_tokens',
      env: '',
      group: 'auth',
      type: 'bool',
      value: true,
      default_value: true,
      source: 'default',
      locked: false,
    },
  ])
  const sec = grouped.find((g) => g.group === 'security')
  assert.ok(sec && sec.items.some((it) => it.key === 'personal_access_tokens'))

  i18n.setLang('zh-CN')
  assert.equal(i18n.t('admin.sysSettings.item.personal_access_tokens.label'), '允许个人访问令牌')
  assert.ok(i18n.t('error.tokens_disabled').includes('个人访问令牌'))
  i18n.setLang('en')
  assert.equal(i18n.t('admin.sysSettings.item.personal_access_tokens.label'), 'Allow personal access tokens')
  assert.ok(i18n.t('error.tokens_disabled').includes('Personal access tokens are disabled'))
}

console.log('test-tokens: ok')
