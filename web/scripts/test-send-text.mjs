import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const sendTextPath = fileURLToPath(new URL('../src/terminal/sendText.ts', import.meta.url))
const sendTextSrc = readFileSync(sendTextPath, 'utf8')
const { outputText: sendTextJS } = ts.transpileModule(sendTextSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { MAX_SEND_TEXT, normalizeSendText, normalizeInlineText, needsPasteNormalize } = await import(
  `data:text/javascript;base64,${Buffer.from(sendTextJS).toString('base64')}`
)

const busyCodePath = fileURLToPath(new URL('../src/terminal/busyCode.ts', import.meta.url))
const busyCodeSrc = readFileSync(busyCodePath, 'utf8')
const { outputText: busyCodeJS } = ts.transpileModule(busyCodeSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { NOTHING_PRESSED, isNothingPressedCode } = await import(
  `data:text/javascript;base64,${Buffer.from(busyCodeJS).toString('base64')}`
)

// 1. Shared cross-language test fixture (exact same cases as Go TestNormalizeSendTextSharedCases).
const fixturePath = fileURLToPath(new URL('../../internal/web/testdata/send_text_cases.json', import.meta.url))
const cases = JSON.parse(readFileSync(fixturePath, 'utf8'))
assert.ok(Array.isArray(cases) && cases.length >= 10, 'shared fixture must contain at least 10 cases')

for (const tc of cases) {
  const got = normalizeSendText(tc.input)
  assert.equal(got, tc.normalized, `${tc.name}: normalizeSendText mismatch`)
  assert.equal(got.trim() !== '', tc.valid, `${tc.name}: valid (non-blank) mismatch`)
  assert.equal(normalizeSendText(got), got, `${tc.name}: normalizeSendText must be idempotent`)
}

// 2. Additional unit checks on MAX_SEND_TEXT, normalizeInlineText, and needsPasteNormalize.
assert.equal(MAX_SEND_TEXT, 100 << 10)
assert.equal(normalizeInlineText('非常抱歉。\u2028目前\x1b\t继续'), '非常抱歉。 目前 继续')
assert.equal(normalizeInlineText('a\r\nb\vc\fd\u0085e\u2029f\x7f\u009bg'), 'a b c d e fg')
assert.equal(needsPasteNormalize('plain text\r\nline 2\tindented'), false)
assert.equal(needsPasteNormalize('非常抱歉。\u2028目前'), true)
assert.equal(needsPasteNormalize('a\u2029b'), true)
assert.equal(needsPasteNormalize('a\vb'), true)
assert.equal(needsPasteNormalize('a\fb'), true)
assert.equal(needsPasteNormalize('a\u0085b'), true)
assert.equal(needsPasteNormalize('a\x1b[201~b'), true)
assert.equal(needsPasteNormalize('a\x7fb'), true)
assert.equal(needsPasteNormalize('a\u009bb'), true)

// 3. NOTHING_PRESSED classifies the new 400 text error codes as nothing pressed.
assert.ok(NOTHING_PRESSED.includes('text_invalid'))
assert.ok(NOTHING_PRESSED.includes('text_too_long'))
assert.equal(isNothingPressedCode('text_invalid'), true)
assert.equal(isNothingPressedCode('text_too_long'), true)

// 4. AgentsChat.tsx refusal mapping & i18n coverage (both zh-CN and en).
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.ok(chatSrc.includes("if (e.code === 'text_invalid') return t('convo.err.textInvalid')"), 'text_invalid must map to convo.err.textInvalid')
assert.ok(chatSrc.includes("if (e.code === 'text_too_long') return t('convo.err.textTooLong')"), 'text_too_long must map to convo.err.textTooLong')
assert.ok(chatSrc.includes("if (e.code === 'bad_request') return t('convo.err.badRequest')"), 'bad_request must map to convo.err.badRequest')
assert.ok(chatSrc.includes("if (e.code === 'unsupported') return t('convo.err.unsupported')"), 'unsupported must map to convo.err.unsupported')
assert.ok(chatSrc.includes("if (e.code === 'host_error') return t('convo.err.other')"), 'host_error must map to convo.err.other')

// convo.err.other must ONLY be referenced for host_error.
const otherRefs = [...chatSrc.matchAll(/convo\.err\.other/g)]
assert.equal(otherRefs.length, 1, 'convo.err.other must only be used once (for host_error)')

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const locales = i18nSrc.split('\n}\n')
assert.ok(locales.length >= 2, 'i18n.ts must contain zh-CN and en locales')

for (const key of [
  'convo.err.textInvalid',
  'convo.err.textTooLong',
  'convo.err.badRequest',
  'convo.err.unsupported',
  'convo.err.other',
  'error.text_invalid',
  'error.text_too_long',
]) {
  assert.ok(locales[0].includes(`'${key}':`), `zh-CN missing i18n key ${key}`)
  assert.ok(locales[1].includes(`'${key}':`), `en missing i18n key ${key}`)
}

console.log(`sendText: ${cases.length} shared cases + unit/refusal/i18n tests passed`)
