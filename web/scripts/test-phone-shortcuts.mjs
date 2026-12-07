import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

// 1. Verify PHONE_QUERY matches prefs.ts phone breakpoint (touch + narrow <= 599px; tablets excluded).
const wbSrc = readSrc('../src/workbench.tsx')
const prefsSrc = readSrc('../src/prefs.ts')
const phoneMatch = /export const PHONE_QUERY = '([^']+)'/.exec(wbSrc)
assert.ok(phoneMatch, 'expected PHONE_QUERY export in workbench.tsx')
assert.equal(phoneMatch[1], '(pointer: coarse) and (max-width: 599px)')
assert.ok(prefsSrc.includes(phoneMatch[1]), 'PHONE_QUERY should match prefs.ts phone query')

// Evaluate the query semantics across device classes.
const matchesPhoneQuery = ({ coarse, width }) => coarse && width <= 599
assert.equal(matchesPhoneQuery({ coarse: true, width: 390 }), true, 'phone 390px is phone')
assert.equal(matchesPhoneQuery({ coarse: true, width: 599 }), true, '599px coarse is phone')
assert.equal(matchesPhoneQuery({ coarse: true, width: 834 }), false, 'portrait tablet 834px keeps shortcuts')
assert.equal(matchesPhoneQuery({ coarse: true, width: 1194 }), false, 'landscape tablet 1194px keeps shortcuts')
assert.equal(matchesPhoneQuery({ coarse: false, width: 390 }), false, 'narrow desktop window keeps shortcuts')

// 2. Verify Conversation.tsx hides both the menu item (pageKeys.item) and sidebar footer button on phone.
const convoSrc = readSrc('../src/terminal/Conversation.tsx')
assert.match(convoSrc, /const isPhone = usePhoneScreen\(\)/)
assert.match(
  convoSrc,
  /\{!isPhone && \(\s*<button type="button" className="icon-btn convo-side-foot-ic" onClick=\{\(\) => setKeysShown\('side'\)\}/,
  'sidebar footer keyboard shortcuts button must be gated by !isPhone',
)
assert.match(
  convoSrc,
  /\.\.\.\(!isPhone \? \[\{ label: t\('pageKeys\.item'\), icon: <Keyboard size=\{16\} \/>, keys: \['\?'\], onSelect: \(\) => setKeysShown\('menu'\) \}\] : \[\]\)/,
  'more-menu keyboard shortcuts item must be gated by !isPhone',
)

// 3. Verify the "?" shortcut itself (helpKey in pageKeys.ts) is untouched and still matches "?".
const pageKeysSrc = readSrc('../src/terminal/pageKeys.ts')
  .replace(/^import .* from '\.\.\/storage'\r?\n/m, 'const local = { get: () => null, set: () => {} };\n')
  .replace(/^import .* from '\.\/railKeys'\r?\n/m, 'const railDigit = () => 0;\n')
// (Node 22+ has a read-only navigator getter: define one only where it is missing.)
if (!globalThis.navigator) Object.defineProperty(globalThis, 'navigator', { value: { platform: 'Linux' }, configurable: true, writable: true })
const { outputText } = ts.transpileModule(pageKeysSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { helpKey } = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
assert.equal(helpKey({ key: '?', ctrlKey: false, metaKey: false, altKey: false, shiftKey: true, isComposing: false, keyCode: 191 }), true)
assert.equal(helpKey({ key: '?', ctrlKey: true, metaKey: false, altKey: false, shiftKey: true, isComposing: false, keyCode: 191 }), false)
assert.match(convoSrc, /if \(!helpKey\(e\) \|\| editable\(e\.target\) \|\| underDialog\(e\) \|\| modalShown\('\[role="menu"\]'\)\) return/)

console.log('phone-shortcuts: all tests passed')
