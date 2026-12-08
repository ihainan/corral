import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import ts from 'typescript-api'

const stubModules = new Map([
  ['../api', 'export const api = async () => ({ ok: true });'],
])

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (stubModules.has(specifier) && context.parentURL?.startsWith('file://')) {
      return { url: `stub:${encodeURIComponent(specifier)}`, shortCircuit: true }
    }
    if ((specifier.startsWith('./') || specifier.startsWith('../')) && context.parentURL?.startsWith('file://')) {
      const base = resolve(dirname(fileURLToPath(context.parentURL)), specifier)
      for (const ext of ['', '.ts', '.tsx']) {
        if (existsSync(base + ext)) {
          return { url: pathToFileURL(base + ext).href, shortCircuit: true }
        }
      }
    }
    return nextResolve(specifier, context)
  },
  load(url, context, nextLoad) {
    if (url.startsWith('stub:')) {
      return { format: 'module', source: stubModules.get(decodeURIComponent(url.slice(5))), shortCircuit: true }
    }
    if (url.startsWith('file://') && (url.endsWith('.ts') || url.endsWith('.tsx'))) {
      const src = readFileSync(fileURLToPath(url), 'utf8')
      const { outputText } = ts.transpileModule(src, {
        fileName: fileURLToPath(url),
        compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
      })
      return { format: 'module', source: outputText, shortCircuit: true }
    }
    return nextLoad(url, context)
  },
})

const { buildFallbackReport, lineShape } = await import('../src/terminal/screenFallback.ts')

// 1. lineShape folds CJK + Latin letters to A, digits to 9, strips ANSI, preserves only UI whitelist glyphs (box lines & UI symbols), folds all other punctuation to #, truncates to 80 chars.
assert.equal(lineShape('──── ZGCAI 两院内部博客系统 ─'), '──── AAAAA AAAAAAAA ─')
assert.equal(lineShape('\x1b[1;32m❯ 1. Submit answers\x1b[0m'), '❯ 9# AAAAAA AAAAAAA')
assert.equal(lineShape('  │ ● 问题 123：要不要删？'), '  │ ● AA 999#AAAA#')
assert.equal(lineShape('  ↑ 10 more lines'), '  ↑ 99 AAAA AAAAA')
assert.equal(lineShape('!@#$%^&*./_-+=?'), '###############')
assert.equal(lineShape('./_secret/path?k=v&x=1'), '###AAAAAA#AAAA#A#A#A#9')

const over80 = '─'.repeat(10) + ' SecretToken9999 ' + '机密内容'.repeat(30)
const folded = lineShape(over80)
assert.equal([...folded].length, 80, `expected 80 code points, got ${[...folded].length}`)
assert.ok(!/[a-zB-Z0-8\u4e00-\u9fff]/.test(folded), `folded shape leaked raw text: ${folded}`)

// 2. buildFallbackReport pinpoints exact failing rule & line shape with zero raw text.
const badTailScreen = [
  '←  ☒ 讨论功能  ☒ 段落讨论  ✔ Submit  →',
  '',
  'Review your answers',
  '',
  '  ● 讨论要不要删？',
  '    → 保留',
  '',
  '❯ 1. Submit answers',
  '  2. Cancel',
  'ZGCAI 内部机密 2026',
].join('\n')

const rep = buildFallbackReport('claude', badTailScreen)
assert.equal(rep.agent, 'claude')
assert.equal(rep.lines, 10)
assert.equal(rep.rule, 'review_bad_tail')
assert.equal(rep.fail_line, 9)
assert.equal(rep.fail_shape, 'AAAAA AAAA 9999')
const serialized = JSON.stringify(rep)
for (const secret of ['ZGCAI', '内部机密', '2026', '讨论', '保留', 'Submit', 'Cancel']) {
  assert.ok(!serialized.includes(secret), `fallback payload leaked raw screen text "${secret}": ${serialized}`)
}

// 3. Stale review separated by rule reports review_rule_before_menu.
const staleReview = [
  'Review your answers',
  '  ● Earlier?',
  '    → Yes',
  '────────────────────────────────',
  '❯ 1. Submit answers',
  '  2. Cancel',
].join('\n')
const repStale = buildFallbackReport('claude', staleReview)
assert.equal(repStale.rule, 'review_rule_before_menu')
assert.equal(repStale.fail_line, 3)
assert.equal(repStale.fail_shape, '────────────────────────────────')

// 4. ReplyDialog.tsx wires reportScreenFallback on the panel.waiting fallback path.
const replySrc = readFileSync(resolve(dirname(fileURLToPath(import.meta.url)), '../src/terminal/ReplyDialog.tsx'), 'utf8')
assert.match(replySrc, /reportScreenFallback\(target\.agent, screen\.text\)/, 'ReplyDialog.tsx must report screen fallback on panel.waiting path')

console.log('screenFallback: all tests passed')
