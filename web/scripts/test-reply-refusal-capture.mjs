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
const logicUrl = loadTs('../src/pages/adminSettingsLogic.ts', {
  '../i18n': i18nUrl,
  './pageText': pageTextUrl,
})
const logic = await import(logicUrl)
const navUrl = loadTs('../src/pages/settingsNav.ts', { '../i18n': i18nUrl })
const nav = await import(navUrl)

// 1. Verify i18n keys exist in both zh-CN and en, and zh-CN copy uses full-width punctuation without exclamation marks.
const keys = [
  'admin.refusals.empty',
  'admin.refusals.hint',
  'admin.refusals.dropped',
  'admin.refusals.screenSource',
  'admin.refusals.screenFromCache',
  'admin.refusals.refresh',
  'admin.refusals.clear',
  'admin.refusals.clearTitle',
  'admin.refusals.clearBody',
  'admin.refusals.cleared',
  'admin.refusals.filterReason',
  'admin.refusals.filterHost',
  'admin.refusals.filterAgent',
  'admin.refusals.allReasons',
  'admin.refusals.allHosts',
  'admin.refusals.allAgents',
  'admin.refusals.user',
  'admin.refusals.terminalSize',
  'admin.refusals.errorResponse',
  'admin.refusals.screenText',
  'admin.refusals.logExpected',
  'admin.refusals.downloadFixture',
  'admin.refusals.downloading',
  'admin.refusals.downloadDone',
  'admin.refusals.downloadFailed',
  'admin.refusals.stage.before_text',
  'reply.refusalRecorded',
  'reply.refusalRecordedSep',
  'auditAction.admin.reply_refusals_clear',
  'admin.sysSettings.item.reply_refusal_notify.label',
  'admin.sysSettings.item.reply_refusal_notify.desc',
]

i18n.setLang('zh-CN')
for (const k of keys) {
  assert.ok(i18n.hasKey(k), `missing zh-CN key: ${k}`)
  const v = i18n.t(k)
  assert.ok(v.length > 0, `empty zh-CN value for ${k}`)
  assert.ok(!/[!！]/.test(v), `zh-CN key ${k} must not contain exclamation mark: ${v}`)
}
assert.equal(i18n.t('reply.refusalRecorded'), '这次的现场会记录下来，供管理员排查。')

i18n.setLang('en')
for (const k of keys) {
  assert.ok(i18n.hasKey(k), `missing en key: ${k}`)
  assert.ok(i18n.t(k).length > 0, `empty en value for ${k}`)
}

// 2. Verify reply_refusal_notify is wired into features group and settings search.
const grouped = logic.groupSettings([
  { key: 'reply_refusal_notify', group: 'features', type: 'bool', value: true, default_value: true, source: 'default', locked: false },
  { key: 'code_server', group: 'features', type: 'bool', value: false, default_value: false, source: 'default', locked: false },
])
const featGroup = grouped.find((g) => g.group === 'features')
assert.ok(featGroup && featGroup.items.some((it) => it.key === 'reply_refusal_notify'), 'reply_refusal_notify missing from features group')
assert.ok(
  nav.SETTINGS_ITEMS.some((it) => it.id === 'reply_refusal_notify' && it.cat === 'sysconf' && it.sub === 'features'),
  'reply_refusal_notify missing from SETTINGS_ITEMS',
)

// 3. Verify appendRefusalRecorded behavior in both zh-CN and en (only appends when recorded=true, no duplication).
const askCardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/askCard.tsx', import.meta.url)), 'utf8')
const fnMatch = askCardSrc.match(/export function appendRefusalRecorded[\s\S]*?\n\}/)
assert.ok(fnMatch, 'appendRefusalRecorded not found in askCard.tsx')
const { outputText: helperJs } = ts.transpileModule(
  `import { t } from '${i18nUrl}';\n${fnMatch[0]}\n`,
  { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
)
const { appendRefusalRecorded } = await import(`data:text/javascript;base64,${Buffer.from(helperJs).toString('base64')}`)

i18n.setLang('zh-CN')
assert.equal(appendRefusalRecorded('菜单已变化，请重新选择', false), '菜单已变化，请重新选择')
assert.equal(appendRefusalRecorded('菜单已变化，请重新选择', true), '菜单已变化，请重新选择。这次的现场会记录下来，供管理员排查。')
assert.equal(appendRefusalRecorded('卡片内容不一致，请到终端查看。', true), '卡片内容不一致，请到终端查看。这次的现场会记录下来，供管理员排查。')
assert.equal(
  appendRefusalRecorded('卡片内容不一致，请到终端查看。这次的现场会记录下来，供管理员排查。', true),
  '卡片内容不一致，请到终端查看。这次的现场会记录下来，供管理员排查。',
)

i18n.setLang('en')
assert.equal(appendRefusalRecorded('The menu changed.', false), 'The menu changed.')
assert.equal(appendRefusalRecorded('The menu changed.', true), 'The menu changed. Diagnostics from this refusal will be recorded for administrators.')
assert.equal(appendRefusalRecorded('The menu changed', true), 'The menu changed. Diagnostics from this refusal will be recorded for administrators.')

// 4. Verify Admin.tsx renders collapsed full-screen text, filters, clear, and fixture download.
const adminSrc = readFileSync(fileURLToPath(new URL('../src/pages/Admin.tsx', import.meta.url)), 'utf8')
assert.ok(adminSrc.includes("'/api/admin/reply-refusals'"), 'Admin.tsx missing reply-refusals API')
assert.ok(adminSrc.includes('/export'), 'Admin.tsx missing fixture export call')
assert.ok(adminSrc.includes('admin.refusals.downloadFixture'), 'Admin.tsx missing downloadFixture button')
assert.ok(adminSrc.includes('admin.refusals.filterReason'), 'Admin.tsx missing reason filter')
assert.ok(adminSrc.includes('admin.refusals.filterHost'), 'Admin.tsx missing host filter')
assert.ok(adminSrc.includes('admin.refusals.filterAgent'), 'Admin.tsx missing agent filter')
assert.ok(
  adminSrc.includes('<details className="audit-raw">\n          <summary>{t(\'admin.refusals.screenText\')}</summary>'),
  'Full screen text must be collapsed by default (<details> without open)',
)

console.log('reply-refusal-capture: all frontend tests passed')
