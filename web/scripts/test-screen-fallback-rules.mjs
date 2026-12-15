import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const rootDir = resolve(dirname(fileURLToPath(import.meta.url)), '../..')
const askSrc = readFileSync(resolve(rootDir, 'web/src/terminal/askScreen.ts'), 'utf8')
const fbSrc = readFileSync(resolve(rootDir, 'web/src/terminal/screenFallback.ts'), 'utf8')
const goSrc = readFileSync(resolve(rootDir, 'internal/web/screen_fallback.go'), 'utf8')
const i18nSrc = readFileSync(resolve(rootDir, 'web/src/i18n.ts'), 'utf8')

const sorted = (s) => [...s].sort()

// 1. Rules emitted by askScreen.ts and screenFallback.ts.
const emittedRules = new Set()
for (const src of [askSrc, fbSrc]) {
  for (const m of src.matchAll(/\brule:\s*'([a-z0-9_]+)'/g)) {
    emittedRules.add(m[1])
  }
}
assert.ok(emittedRules.size >= 15, `expected >= 15 emitted rules, got ${emittedRules.size}`)

// 2. Go knownFallbackRules map.
const goMapMatch = goSrc.match(/knownFallbackRules\s*=\s*map\[string\]struct\{\}\s*\{([\s\S]*?)\n\t\}/)
assert.ok(goMapMatch, 'knownFallbackRules map not found in internal/web/screen_fallback.go')
const goRules = new Set([...goMapMatch[1].matchAll(/"([a-z0-9_]+)"\s*:/g)].map((m) => m[1]))

assert.deepEqual(
  sorted(goRules),
  sorted(emittedRules),
  `Go knownFallbackRules mismatch with TS emitted rules (missing in Go: ${sorted([...emittedRules].filter((r) => !goRules.has(r)))}; extra in Go: ${sorted([...goRules].filter((r) => !emittedRules.has(r)))})`,
)

// 3. Go screenFallbackRuleDesc switch cases.
const goDescMatch = goSrc.match(/func screenFallbackRuleDesc\([\s\S]*?\n\}/)
assert.ok(goDescMatch, 'screenFallbackRuleDesc not found in internal/web/screen_fallback.go')
const goDescRules = new Set([...goDescMatch[0].matchAll(/case\s+"([a-z0-9_]+)"/g)].map((m) => m[1]))
assert.deepEqual(
  sorted(goDescRules),
  sorted(emittedRules),
  `Go screenFallbackRuleDesc mismatch (missing: ${sorted([...emittedRules].filter((r) => !goDescRules.has(r)))}; extra: ${sorted([...goDescRules].filter((r) => !emittedRules.has(r)))})`,
)

// 4. Web i18n zh-CN and en rule descriptions (plus 'other').
const zhStart = i18nSrc.indexOf('const zh = {')
const enStart = i18nSrc.indexOf('const en: Record<Key, string> = {')
assert.ok(zhStart >= 0 && enStart > zhStart, 'could not locate zh and en tables in web/src/i18n.ts')
const zhBlock = i18nSrc.slice(zhStart, enStart)
const enBlock = i18nSrc.slice(enStart)

const extractI18nRules = (block) => {
  const out = new Set()
  for (const m of block.matchAll(/'admin\.fallbacks\.rule\.([a-z0-9_]+)'\s*:\s*'([^']+)'/g)) {
    if (m[2].trim()) out.add(m[1])
  }
  return out
}

const zhRules = extractI18nRules(zhBlock)
const enRules = extractI18nRules(enBlock)
assert.ok(zhRules.has('other'), 'zh-CN missing admin.fallbacks.rule.other')
assert.ok(enRules.has('other'), 'en missing admin.fallbacks.rule.other')
zhRules.delete('other')
enRules.delete('other')

assert.deepEqual(
  sorted(zhRules),
  sorted(emittedRules),
  `zh-CN admin.fallbacks.rule.* mismatch (missing: ${sorted([...emittedRules].filter((r) => !zhRules.has(r)))}; extra: ${sorted([...zhRules].filter((r) => !emittedRules.has(r)))})`,
)
assert.deepEqual(
  sorted(enRules),
  sorted(emittedRules),
  `en admin.fallbacks.rule.* mismatch (missing: ${sorted([...emittedRules].filter((r) => !enRules.has(r)))}; extra: ${sorted([...enRules].filter((r) => !emittedRules.has(r)))})`,
)

console.log(`screen-fallback-rules: all ${emittedRules.size} rules match across TS, Go, zh-CN, and en`)
