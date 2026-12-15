import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const rootDir = resolve(here, '../..')

function loadTs(relPath, extraImports = {}) {
  let src = readFileSync(resolve(here, relPath), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    fileName: resolve(here, relPath),
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const apiCalls = []
globalThis.__fallbackApiStub = (method, path, body) => {
  apiCalls.push({ method, path, body })
  return Promise.resolve({ ok: true })
}
const apiStubUrl = `data:text/javascript;base64,${Buffer.from(
  'export const api = (...args) => globalThis.__fallbackApiStub(...args);\n',
).toString('base64')}`

const wrapWidthUrl = loadTs('../src/terminal/wrapWidth.ts')
const screenDecorUrl = loadTs('../src/terminal/screenDecor.ts')
const askScreenUrl = loadTs('../src/terminal/askScreen.ts', {
  './screenDecor': screenDecorUrl,
  './wrapWidth': wrapWidthUrl,
})
const screenFallbackUrl = loadTs('../src/terminal/screenFallback.ts', {
  '../api': apiStubUrl,
  './askScreen': askScreenUrl,
})

const {
  buildFallbackReport,
  coarseFallbackSignature,
  coarsenShapeLine,
  lineShape,
  reportScreenFallback,
  resetFallbackDedupForTest,
} = await import(screenFallbackUrl)

// 1. lineShape folds CJK + Latin letters to A, digits to 9, strips ANSI, preserves only UI whitelist glyphs (box lines & UI symbols), folds all other punctuation to #, truncates to 80 chars.
assert.equal(lineShape('──── Acme 团队内部博客系统 ─'), '──── AAAA AAAAAAAA ─')
assert.equal(lineShape('\x1b[1;32m❯ 1. Submit answers\x1b[0m'), '❯ 9# AAAAAA AAAAAAA')
assert.equal(lineShape('  │ ● 问题 123：要不要删？'), '  │ ● AA 999#AAAA#')
assert.equal(lineShape('  ↑ 10 more lines'), '  ↑ 99 AAAA AAAAA')
assert.equal(lineShape('!@#$%^&*./_-+=?'), '###############')
assert.equal(lineShape('./_secret/path?k=v&x=1'), '###AAAAAA#AAAA#A#A#A#9')

const over80 = '─'.repeat(10) + ' SecretToken9999 ' + '机密内容'.repeat(30)
const folded = lineShape(over80)
assert.equal([...folded].length, 80, `expected 80 code points, got ${[...folded].length}`)
assert.ok(!/[a-zB-Z0-8\u4e00-\u9fff]/.test(folded), `folded shape leaked raw text: ${folded}`)

// 2. buildFallbackReport pinpoints exact failing rule, fail_line, fail_index (index inside shapes[]),
//    and line shape with zero raw text.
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
  'Acme 内部机密 2026',
].join('\n')

const rep = buildFallbackReport('claude', badTailScreen)
assert.equal(rep.agent, 'claude')
assert.equal(rep.lines, 10)
assert.equal(rep.rule, 'review_bad_tail')
assert.equal(rep.fail_line, 9)
assert.equal(rep.fail_index, 6, 'fail_index must be the 0-based index in non-blank shapes[] (not raw line 9)')
assert.equal(rep.shapes[rep.fail_index], rep.fail_shape)
assert.equal(rep.fail_shape, 'AAAA AAAA 9999')
const serialized = JSON.stringify(rep)
for (const secret of ['Acme', '内部机密', '2026', '讨论', '保留', 'Submit', 'Cancel']) {
  assert.ok(!serialized.includes(secret), `fallback payload leaked raw screen text "${secret}": ${serialized}`)
}

// 3. Stale review separated by rule reports review_rule_before_menu with exact fail_index.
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
assert.equal(repStale.fail_index, 3)
assert.equal(repStale.fail_shape, '────────────────────────────────')
assert.equal(repStale.shapes[repStale.fail_index], repStale.fail_shape)

// 4. fail_index is -1 when no failing line exists (empty screen / no_matching_dialog)
//    OR when the failing line sits before the last 24 non-blank lines kept in shapes[].
const emptyRep = buildFallbackReport('claude', '   \n  \n')
assert.equal(emptyRep.rule, 'empty_screen')
assert.equal(emptyRep.fail_line, -1)
assert.equal(emptyRep.fail_index, -1)

const clippedTailLines = [
  'Review your answers',
  '  ● Earlier?',
  '    → Yes',
  '────────────────────────────────',
  '❯ 1. Submit answers',
  '  2. Cancel',
  ...Array.from({ length: 24 }, (_, i) => `Trailing line ${i + 1}`),
]
const repClipped = buildFallbackReport('claude', clippedTailLines.join('\n'))
assert.equal(repClipped.shapes.length, 24)
assert.equal(repClipped.fail_line, 3)
assert.equal(repClipped.fail_index, -1, 'fail_line sliced out of last 24 non-blank shapes must yield fail_index = -1')

// 4b. Round 4 Item 7: Codex plan bad tail with separator line or blank line before
//     failing footer line must report exact original lineIndex and matching fail_index.
{
  const codexPlanWithRule = [
    'Implement this plan?',
    '› 1. Yes',
    '  2. No',
    '──────────',
    'Enter to confirm',
  ].join('\n')
  const repRule = buildFallbackReport('codex', codexPlanWithRule)
  assert.equal(repRule.rule, 'codex_plan_bad_tail')
  assert.equal(repRule.fail_line, 4, 'Codex plan with divider must point fail_line to line 4 (not divider line 3)')
  assert.equal(repRule.fail_index, 4, 'Codex plan with divider must point fail_index to shapes[4]')
  assert.equal(repRule.shapes[repRule.fail_index], repRule.fail_shape, 'shapes[fail_index] must equal fail_shape')

  const codexPlanWithBlank = [
    'Implement this plan?',
    '› 1. Yes',
    '  2. No',
    '',
    'Enter to confirm',
  ].join('\n')
  const repBlank = buildFallbackReport('codex', codexPlanWithBlank)
  assert.equal(repBlank.rule, 'codex_plan_bad_tail')
  assert.equal(repBlank.fail_line, 4, 'Codex plan with blank line must point fail_line to line 4')
  assert.equal(repBlank.fail_index, 3, 'Codex plan with blank line must point fail_index to shapes[3] (not -1)')
  assert.equal(repBlank.shapes[repBlank.fail_index], repBlank.fail_shape, 'shapes[fail_index] must equal fail_shape')
}

// 5. Cross-language shared fixture test: TS coarsenShapeLine & coarseFallbackSignature must
//    match internal/web/testdata/screen_fallback_coarse_cases.json byte-for-byte with Go.
{
  const fixturePath = resolve(rootDir, 'internal/web/testdata/screen_fallback_coarse_cases.json')
  const fixture = JSON.parse(readFileSync(fixturePath, 'utf8'))
  assert.ok(fixture.lines.length >= 10, 'shared fixture must include line cases')
  assert.ok(fixture.signatures.length >= 3, 'shared fixture must include signature cases')

  for (const tc of fixture.lines) {
    assert.equal(
      coarsenShapeLine(tc.folded),
      tc.want,
      `coarsenShapeLine(${tc.name}: ${JSON.stringify(tc.folded)}) mismatch`,
    )
  }

  const sigByName = new Map()
  for (const sc of fixture.signatures) {
    const got = coarseFallbackSignature(sc.agent, sc.rule, sc.fail_shape, sc.shapes)
    assert.equal(got, sc.want_signature, `coarseFallbackSignature(${sc.name}) mismatch`)
    sigByName.set(sc.name, got)
  }
  assert.equal(
    sigByName.get('claude_ask_2_opts_width_60'),
    sigByName.get('claude_ask_4_opts_longer_question_width_120'),
    '2-opt width-60 and 4-opt width-120 ask dialogs must produce identical coarse signatures',
  )
  assert.notEqual(
    sigByName.get('claude_ask_2_opts_width_60'),
    sigByName.get('different_footer_hint_separates'),
    'different footer hint structure must produce distinct coarse signatures',
  )

  // Block elements (U+2580-U+259F, e.g. QR codes, bar charts) must collapse to a
  // single fixed placeholder without leaking length/spaces, while box drawing
  // (U+2500-U+257F) is preserved; distinct QR codes must produce identical results.
  const hasBlockChar = (s) => /[\u2580-\u259f]/.test(s)
  assert.ok(fixture.fold_lines.length >= 5, 'shared fixture must include fold_lines block-char cases')
  for (const fc of fixture.fold_lines) {
    const got = lineShape(fc.raw)
    assert.equal(hasBlockChar(got), false, `lineShape(${fc.name}) leaked block element: ${got}`)
    assert.equal(got, fc.want, `lineShape(${fc.name}: ${JSON.stringify(fc.raw)}) mismatch`)
    assert.equal(lineShape(got), got, `lineShape(${fc.name}) must be idempotent`)
  }
  // All 4 QR representations (##, **, ●●, █▀▄) × 2 distinct payloads must collapse
  // via buildFallbackReport to the exact same 3 lines (header, "#", footer) with zero
  // block chars or QR matrices left, and produce identical coarse signatures.
  assert.ok(fixture.qr_screens.length >= 8, 'shared fixture must include all 4 QR formats × 2 payloads')
  const qrReports = fixture.qr_screens.map((qr) => {
    const rep = buildFallbackReport(qr.agent, qr.lines.join('\n'))
    const joined = JSON.stringify(rep)
    assert.equal(hasBlockChar(joined), false, `QR ${qr.name} leaked block element: ${joined}`)
    assert.equal(rep.shapes.length, 3, `QR ${qr.name} expected 3 collapsed lines, got ${rep.shapes.length}: ${JSON.stringify(rep.shapes)}`)
    assert.equal(rep.shapes[1], '#', `QR ${qr.name} graphic block must collapse to single "#"`)
    assert.ok(!joined.includes('##') && !joined.includes('●●'), `QR ${qr.name} leaked ASCII/dot QR modules: ${joined}`)
    return {
      name: qr.name,
      shapes: rep.shapes,
      sig: coarseFallbackSignature(rep.agent, rep.rule, rep.fail_shape, rep.shapes),
    }
  })
  for (let i = 1; i < qrReports.length; i++) {
    assert.deepEqual(qrReports[i].shapes, qrReports[0].shapes, `QR ${qrReports[i].name} shapes differed from ${qrReports[0].name}`)
    assert.equal(qrReports[i].sig, qrReports[0].sig, `QR ${qrReports[i].name} signature differed from ${qrReports[0].name}`)
  }

  // Real waiting-screen fixtures must NOT be altered by graphic-region collapsing.
  const realSample = readFileSync(resolve(rootDir, 'internal/convo/testdata/prompt-semantic/real-2.1.341-askmulti-q1.txt'), 'utf8')
  const realRep = buildFallbackReport('claude', realSample)
  assert.ok(realRep.shapes.length >= 10, `real ask dialog should keep all dialog lines, got ${realRep.shapes.length}`)
  assert.ok(realRep.shapes.some((l) => l.startsWith('────')), 'real ask dialog horizontal rule must stay intact')
}

// 6. Client 10-minute dedup uses the exact same coarse signature as server shape_hash.
{
  resetFallbackDedupForTest()
  apiCalls.length = 0
  const realDateNow = Date.now
  let fakeNow = 1_700_000_000_000
  Date.now = () => fakeNow
  try {
    const reviewScreenA = [
      'Review your answers',
      '  ● Short question?',
      '    → Option A',
      '❯ 1. Submit answers',
      '  2. Cancel',
      'Unexpected footer alpha 1',
    ].join('\n')
    const reviewScreenB = [
      'Review your answers',
      '  ● A completely different much longer question wording here?',
      '    → Option alpha beta gamma',
      '  ● Second question line?',
      '    → Another choice',
      '❯ 1. Submit answers',
      '  2. Cancel',
      'Totally different footer beta 99999',
    ].join('\n')
    const differentFailScreen = [
      'Review your answers',
      '  ● Short question?',
      '    → Option A',
      '❯ 1. Submit answers',
      '  2. Cancel',
      '──── ⚠ Error: failed ────',
    ].join('\n')

    reportScreenFallback('claude', reviewScreenA, 'sess-1')
    assert.equal(apiCalls.length, 1, 'first report must be sent')
    assert.equal(apiCalls[0].body.fail_index, 5)
    assert.equal(apiCalls[0].body.session_id, 'sess-1')

    // Within 10m, different wording + extra Q/A pair + different tail words -> SAME coarse signature -> deduped!
    fakeNow += 2 * 60_000
    reportScreenFallback('claude', reviewScreenB, 'sess-1')
    assert.equal(apiCalls.length, 1, 'matching coarse signature within 10m must be deduplicated client-side')

    // Different failing line structure -> distinct coarse signature -> sent immediately!
    reportScreenFallback('claude', differentFailScreen, 'sess-1')
    assert.equal(apiCalls.length, 2, 'different coarse signature must not be deduplicated')

    // After 10 minutes elapse -> first coarse signature is sent again.
    fakeNow += 9 * 60_000
    reportScreenFallback('claude', reviewScreenB, 'sess-1')
    assert.equal(apiCalls.length, 3, 'same coarse signature after 10m window must send again')
  } finally {
    Date.now = realDateNow
  }
}

// 7. ReplyDialog.tsx wires reportScreenFallback on the panel.waiting fallback path.
const replySrc = readFileSync(resolve(here, '../src/terminal/ReplyDialog.tsx'), 'utf8')
assert.match(replySrc, /reportScreenFallback\(target\.agent, screen\.text/, 'ReplyDialog.tsx must report screen fallback on panel.waiting path')

// 8. Three-way consistency check: rules emitted by askScreen.ts / screenFallback.ts,
//    Go knownFallbackRules + screenFallbackRuleDesc, and web i18n (zh-CN + en) must match exactly.
{
  const askSrc = readFileSync(resolve(rootDir, 'web/src/terminal/askScreen.ts'), 'utf8')
  const fbSrc = readFileSync(resolve(rootDir, 'web/src/terminal/screenFallback.ts'), 'utf8')
  const goSrc = readFileSync(resolve(rootDir, 'internal/web/screen_fallback.go'), 'utf8')
  const i18nSrc = readFileSync(resolve(rootDir, 'web/src/i18n.ts'), 'utf8')

  const emittedRules = new Set()
  for (const src of [askSrc, fbSrc]) {
    for (const m of src.matchAll(/\brule:\s*'([a-z0-9_]+)'/g)) {
      emittedRules.add(m[1])
    }
  }
  assert.ok(emittedRules.size >= 15, `expected >= 15 emitted rules, got ${emittedRules.size}`)

  const goMapMatch = goSrc.match(/knownFallbackRules\s*=\s*map\[string\]struct\{\}\s*\{([\s\S]*?)\n\t\}/)
  assert.ok(goMapMatch, 'knownFallbackRules map not found in internal/web/screen_fallback.go')
  const goRules = new Set([...goMapMatch[1].matchAll(/"([a-z0-9_]+)"\s*:/g)].map((m) => m[1]))

  const sorted = (s) => [...s].sort()
  assert.deepEqual(
    sorted(goRules),
    sorted(emittedRules),
    `Go knownFallbackRules must match askScreen.ts/screenFallback.ts emitted rules (missing in Go: ${sorted([...emittedRules].filter((r) => !goRules.has(r)))}, extra in Go: ${sorted([...goRules].filter((r) => !emittedRules.has(r)))})`,
  )

  const goDescMatch = goSrc.match(/func screenFallbackRuleDesc\([\s\S]*?\n\}/)
  assert.ok(goDescMatch, 'screenFallbackRuleDesc function not found in internal/web/screen_fallback.go')
  const goDescRules = new Set([...goDescMatch[0].matchAll(/case\s+"([a-z0-9_]+)"/g)].map((m) => m[1]))
  assert.deepEqual(
    sorted(goDescRules),
    sorted(emittedRules),
    `Go screenFallbackRuleDesc cases must match emitted rules (missing: ${sorted([...emittedRules].filter((r) => !goDescRules.has(r)))})`,
  )

  // Check both zh-CN and en dictionaries in i18n.ts.
  const zhStart = i18nSrc.indexOf('const zh = {')
  const enStart = i18nSrc.indexOf('const en: Record<Key, string> = {')
  assert.ok(zhStart >= 0 && enStart > zhStart, 'could not locate zh and en blocks in web/src/i18n.ts')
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
    `zh-CN admin.fallbacks.rule.* must match emitted rules (missing: ${sorted([...emittedRules].filter((r) => !zhRules.has(r)))})`,
  )
  assert.deepEqual(
    sorted(enRules),
    sorted(emittedRules),
    `en admin.fallbacks.rule.* must match emitted rules (missing: ${sorted([...emittedRules].filter((r) => !enRules.has(r)))})`,
  )
}

console.log('screenFallback: all tests passed')
