import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/pickerNav.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { initialPickerHighlight, nextPickerHighlight } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

const keys = ['a1', 'a2', 'a3', 'a4']

// 1. Opening picker with empty query highlights the current session if it is in the list.
assert.equal(initialPickerHighlight(keys, 'a3', ''), 'a3')
assert.equal(initialPickerHighlight(keys, 'a3', '   '), 'a3')

// 2. ArrowDown / ArrowUp move starting from the current session, wrapping cleanly.
assert.equal(nextPickerHighlight(keys, 'a3', 1), 'a4')
assert.equal(nextPickerHighlight(keys, 'a4', 1), 'a1')
assert.equal(nextPickerHighlight(keys, 'a3', -1), 'a2')
assert.equal(nextPickerHighlight(keys, 'a1', -1), 'a4')

// 3. Typing filter text resets highlight to the first matching row.
assert.equal(initialPickerHighlight(['a2', 'a4'], 'a4', 'corral'), 'a2')
assert.equal(initialPickerHighlight(['a4'], 'a1', 'foo'), 'a4')

// 4. Current session not in list -> null highlight, ArrowDown goes to first, ArrowUp goes to last.
assert.equal(initialPickerHighlight(keys, 'missing', ''), null)
assert.equal(nextPickerHighlight(keys, null, 1), 'a1')
assert.equal(nextPickerHighlight(keys, null, -1), 'a4')

// 5. Empty list -> null.
assert.equal(initialPickerHighlight([], 'a1', ''), null)
assert.equal(nextPickerHighlight([], 'a1', 1), null)

console.log('picker nav tests: ok')
