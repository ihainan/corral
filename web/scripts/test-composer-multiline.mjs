import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTS(relPath, replacements = []) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  assert.ok(existsSync(full), `missing module: ${relPath}`)
  let src = readFileSync(full, 'utf8')
  for (const [pattern, rep] of replacements) src = src.replace(pattern, rep)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const sendTextSrc = readFileSync(fileURLToPath(new URL('../src/terminal/sendText.ts', import.meta.url)), 'utf8')
const sendTextJs = ts.transpileModule(sendTextSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const sendTextUrl = `data:text/javascript;base64,${Buffer.from(sendTextJs).toString('base64')}`

const { planComposerSend } = await loadTS('../src/terminal/composerMultiline.ts', [
  [/['"]\.\/sendText['"]/, JSON.stringify(sendTextUrl)],
])

// 1. Single-line input never requires multiline confirmation, even without bracketed paste.
{
  const p = planComposerSend('ls -la', true, false)
  assert.equal(p.needsConfirm, false)
  assert.equal(p.lineCount, 1)
  assert.equal(p.payload, 'ls -la\r')
}
{
  const p = planComposerSend('', true, false)
  assert.equal(p.needsConfirm, false)
  assert.equal(p.lineCount, 0)
  assert.equal(p.payload, '\r')
}

// 2. Multiline input WITH bracketed paste mode enabled wraps payload and does not require confirmation.
{
  const p = planComposerSend('echo 1\necho 2', true, true)
  assert.equal(p.needsConfirm, false)
  assert.equal(p.lineCount, 2)
  assert.equal(p.payload, '\x1b[200~echo 1\recho 2\x1b[201~\r')
}

// 3. Multiline input WITHOUT bracketed paste mode MUST require confirmation for both send and insert.
{
  const pSend = planComposerSend('echo 1\necho 2\necho 3', true, false)
  assert.equal(pSend.needsConfirm, true)
  assert.equal(pSend.lineCount, 3)
  assert.equal(pSend.payload, 'echo 1\recho 2\recho 3\r')

  const pInsert = planComposerSend('echo 1\necho 2', false, false)
  assert.equal(pInsert.needsConfirm, true)
  assert.equal(pInsert.lineCount, 2)
  assert.equal(pInsert.payload, 'echo 1\recho 2')
}

// 4. Trailing newline and non-LF line separators (CRLF, CR, U+2028) also trigger confirmation without bracketed paste.
for (const sample of ['rm -rf build\n', 'a\r\nb', 'a\rb', 'a\u2028b']) {
  const p = planComposerSend(sample, false, false)
  assert.equal(p.needsConfirm, true, `expected needsConfirm=true for ${JSON.stringify(sample)}`)
}

// 5. Terminal.tsx wires planComposerSend into sendComposer with a <Confirm> dialog and bilingual copy.
const termSrc = readFileSync(fileURLToPath(new URL('../src/pages/Terminal.tsx', import.meta.url)), 'utf8')
assert.match(termSrc, /planComposerSend\(/, 'Terminal.tsx must use planComposerSend in sendComposer')
assert.match(termSrc, /term\.multilineConfirmTitle/, 'Terminal.tsx must render multiline confirmation title')
assert.match(termSrc, /term\.multilineConfirmBody/, 'Terminal.tsx must render multiline confirmation body')
assert.match(termSrc, /term\.multilineConfirmSend/, 'Terminal.tsx must render multiline confirmation action')

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
for (const key of [
  'term.multilineConfirmTitle',
  'term.multilineConfirmBody',
  'term.multilineConfirmInsertBody',
  'term.multilineConfirmSend',
  'term.multilineConfirmInsert',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) || []
  assert.equal(matches.length, 2, `i18n key ${key} must exist in both zh-CN and en (found ${matches.length})`)
}

console.log('test-composer-multiline: ok')
