import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const relPath = (rel) => fileURLToPath(new URL(rel, import.meta.url))
const readText = (rel) => readFileSync(relPath(rel), 'utf8')

// 0. Guard bundle budget: CorralMascot.tsx must stay tiny and lazy-load heavy pose paths.
const rawMascotFile = readText('../src/components/CorralMascot.tsx')
const rawPosesFile = readText('../src/components/corralMascotPoses.ts')

const mascotBytes = Buffer.byteLength(rawMascotFile, 'utf8')
assert.ok(mascotBytes < 4500, `CorralMascot.tsx must stay < 4500 bytes, got ${mascotBytes} bytes`)
assert.ok(
  rawMascotFile.includes("import('./corralMascotPoses')"),
  "CorralMascot.tsx must dynamically import('./corralMascotPoses')",
)
assert.doesNotMatch(
  rawMascotFile,
  /^import\s+(?!type\b)[^\n]*from\s+['"]\.\/corralMascotPoses['"]/m,
  'CorralMascot.tsx must not statically value-import ./corralMascotPoses',
)

// 1. Transpile both corralMascotPoses.ts and CorralMascot.tsx and test virtual SVG trees.
const { outputText: posesJs } = ts.transpileModule(rawPosesFile, {
  compilerOptions: {
    module: ts.ModuleKind.ESNext,
    target: ts.ScriptTarget.ES2022,
  },
})
const posesMod = await import(`data:text/javascript;base64,${Buffer.from(posesJs).toString('base64')}`)
assert.ok(posesMod.RESTING_PATHS && posesMod.SITTING_PATHS, 'corralMascotPoses.ts must export RESTING_PATHS and SITTING_PATHS')

globalThis.__cmReact = {
  Fragment: Symbol('Fragment'),
  createElement(type, props, ...children) {
    const flat = children.flat(Infinity).filter((c) => c !== null && c !== undefined && c !== false && c !== true)
    return { type, props: { ...(props ?? {}), children: flat } }
  },
  useState: (init) => [typeof init === 'function' ? init() : init, () => {}],
  useEffect: () => {},
}

const transformedMascotSrc = rawMascotFile.replace(
  /^import \{[^}]+\} from 'react'\r?\n/m,
  'const React = globalThis.__cmReact;\nconst { useEffect, useState } = React;\n',
)
const { outputText: mascotJs } = ts.transpileModule(transformedMascotSrc, {
  compilerOptions: {
    module: ts.ModuleKind.ESNext,
    target: ts.ScriptTarget.ES2022,
    jsx: ts.JsxEmit.React,
  },
})
const mascotMod = await import(`data:text/javascript;base64,${Buffer.from(mascotJs).toString('base64')}`)
const { CorralMascot, primeMascotPosesForTest } = mascotMod

function collectElements(node, tag, acc = []) {
  if (!node || typeof node !== 'object') return acc
  if (node.type === tag) acc.push(node)
  for (const child of node.props?.children ?? []) collectElements(child, tag, acc)
  return acc
}

const cases = [
  {
    variant: 'bust',
    height: 34,
    className: 'auth-mascot',
    viewBox: '28 40 440 420',
    expectedWidth: Math.round((34 * 440) / 420),
    expectedPaths: 6,
    expectedTokenPrefix: '--mascot-',
  },
  {
    variant: 'resting',
    height: 56,
    className: 'wb-inbox-empty-mascot',
    viewBox: '0 0 512 430',
    expectedWidth: Math.round((56 * 512) / 430),
    expectedPaths: 4,
    expectedTokenPrefix: '--mascot-',
  },
  {
    variant: 'sitting',
    height: 64,
    className: undefined,
    viewBox: '0 0 340 512',
    expectedWidth: Math.round((64 * 340) / 512),
    expectedPaths: 4,
    expectedTokenPrefix: '--mascot-',
  },
  {
    variant: 'watermark',
    height: 60,
    className: 'agents-empty-mascot',
    viewBox: '0 0 512 430',
    expectedWidth: Math.round((60 * 512) / 430),
    expectedPaths: 4,
    expectedTokenPrefix: '--mascot-wm-',
  },
]

function assertSvgShell(tree, c) {
  assert.equal(tree.type, 'svg', `${c.variant}: root must be <svg>`)
  assert.equal(tree.props['aria-hidden'], 'true', `${c.variant}: must set aria-hidden="true"`)
  assert.equal(tree.props.focusable, 'false', `${c.variant}: must set focusable="false"`)
  assert.equal(tree.props['data-mascot'], c.variant, `${c.variant}: must set data-mascot`)
  assert.equal(tree.props.viewBox, c.viewBox, `${c.variant}: viewBox mismatch`)
  assert.equal(tree.props.height, c.height, `${c.variant}: height mismatch`)
  assert.equal(tree.props.width, c.expectedWidth, `${c.variant}: aspect-ratio width mismatch`)

  const classes = String(tree.props.className).split(/\s+/)
  assert.ok(classes.includes('corral-mascot'), `${c.variant}: missing .corral-mascot`)
  assert.ok(classes.includes(`is-${c.variant}`), `${c.variant}: missing .is-${c.variant}`)
  if (c.className) assert.ok(classes.includes(c.className), `${c.variant}: missing custom class ${c.className}`)

  const rects = collectElements(tree, 'rect')
  assert.equal(rects.length, 0, `${c.variant}: mascot must be frameless (no <rect>)`)
}

function assertResolvedPaths(tree, c) {
  const paths = collectElements(tree, 'path')
  assert.equal(paths.length, c.expectedPaths, `${c.variant}: expected ${c.expectedPaths} paths, got ${paths.length}`)
  for (const [idx, p] of paths.entries()) {
    assert.ok(typeof p.props.d === 'string' && p.props.d.trim().length > 20, `${c.variant}: path[${idx}] must have non-empty d`)
    assert.ok(
      typeof p.props.fill === 'string' && p.props.fill.includes(c.expectedTokenPrefix),
      `${c.variant}: path[${idx}] fill must use ${c.expectedTokenPrefix}* token, got ${p.props.fill}`,
    )
  }
  assert.ok(
    typeof paths[0].props.stroke === 'string' && paths[0].props.stroke.includes(c.expectedTokenPrefix),
    `${c.variant}: base silhouette must use rim stroke token`,
  )
}

// 1a. Before corralMascotPoses loads: bust paints synchronously; async poses render exact-box placeholders (0 CLS).
primeMascotPosesForTest(null)
for (const c of cases) {
  const tree = CorralMascot({ variant: c.variant, height: c.height, className: c.className })
  assertSvgShell(tree, c)
  if (c.variant === 'bust') {
    assertResolvedPaths(tree, c)
  } else {
    const paths = collectElements(tree, 'path')
    assert.equal(paths.length, 0, `${c.variant}: pre-load placeholder must have 0 paths before chunk resolves`)
  }
}

// 1b. Supplying _poses directly renders all 4 paths even without priming cache.
for (const c of cases.filter((x) => x.variant !== 'bust')) {
  const tree = CorralMascot({ variant: c.variant, height: c.height, className: c.className, _poses: posesMod })
  assertSvgShell(tree, c)
  assertResolvedPaths(tree, c)
}

// 1c. Once primed via primeMascotPosesForTest, all 4 variants render full paths.
primeMascotPosesForTest(posesMod)
for (const c of cases) {
  const tree = CorralMascot({ variant: c.variant, height: c.height, className: c.className })
  assertSvgShell(tree, c)
  assertResolvedPaths(tree, c)
}

// Default height check (height defaults to 56).
{
  const def = CorralMascot({ variant: 'resting' })
  assert.equal(def.props.height, 56)
  assert.equal(def.props.width, Math.round((56 * 512) / 430))
}

// 2. Verify --mascot-* tokens in light & dark scopes of both app.css and terminal.css.
const requiredTokens = [
  '--mascot-white',
  '--mascot-rim',
  '--mascot-coat',
  '--mascot-scarf',
  '--mascot-scarf-dark',
  '--mascot-wm-white',
  '--mascot-wm-rim',
  '--mascot-wm-coat',
  '--mascot-wm-scarf',
  '--mascot-wm-scarf-dark',
]

const appCss = readText('../src/styles/app.css')
const termCss = readText('../src/styles/terminal.css')

function extractBlock(css, marker) {
  const idx = css.indexOf(marker)
  assert.ok(idx !== -1, `missing CSS block marker: ${marker}`)
  const open = css.indexOf('{', idx)
  let depth = 0
  for (let i = open; i < css.length; i++) {
    if (css[i] === '{') depth++
    else if (css[i] === '}') {
      depth--
      if (depth === 0) return css.slice(open + 1, i)
    }
  }
  throw new Error(`unclosed CSS block for ${marker}`)
}

const appLight = extractBlock(appCss, ':root {')
const appMediaDark = extractBlock(appCss, ":root:not([data-theme='light']) {")
const appAttrDark = extractBlock(appCss, ":root[data-theme='dark'] {")
const termDark = extractBlock(termCss, '.term-root.dark, .term-vars.dark, html.term-dark .overlay .term-vars {')
const termLight = extractBlock(termCss, '.term-root.light, .term-vars.light {')

for (const [name, block] of [
  ['app.css :root', appLight],
  ['app.css media dark', appMediaDark],
  ['app.css data-theme=dark', appAttrDark],
  ['terminal.css dark', termDark],
  ['terminal.css light', termLight],
]) {
  for (const tok of requiredTokens) {
    assert.ok(block.includes(`${tok}:`), `${name} must define ${tok}`)
  }
}

assert.ok(appCss.includes('.corral-mascot {'), 'app.css must style .corral-mascot')
assert.ok(!termCss.includes('.corral-mascot'), 'terminal.css must not duplicate .corral-mascot rules')

// 3. Verify 4 quiet touchpoints, BrandMark preservation, and high-frequency no-go zones.
const authSrc = readText('../src/pages/Auth.tsx')
const appSrc = readText('../src/app.tsx')
const inboxSrc = readText('../src/terminal/FocusInboxView.tsx')
const coldStartSrc = readText('../src/components/ColdStartHostCard.tsx')
const agentsChatSrc = readText('../src/pages/AgentsChat.tsx')
const i18nSrc = readText('../src/i18n.ts')
const convoSrc = readText('../src/terminal/Conversation.tsx')
const newAgentSrc = readText('../src/terminal/newAgent.tsx')
const uiSrc = readText('../src/components/ui.tsx')

assert.ok(authSrc.includes('<CorralMascot variant="bust" height={34} className="auth-mascot" />'), 'Auth.tsx must mount bust mascot')
assert.ok(!authSrc.includes('<BrandMark'), 'Auth.tsx must replace BrandMark with CorralMascot')

assert.ok(appSrc.includes('<CorralMascot variant="bust" height={34} className="auth-mascot" />'), 'app.tsx boot error screen must mount bust mascot')
assert.ok(appSrc.includes('<BrandMark />'), 'app.tsx sidebar must keep BrandMark')

assert.ok(inboxSrc.includes('<CorralMascot variant="resting" height={56} className="wb-inbox-empty-mascot" />'), 'FocusInboxView.tsx must mount resting mascot')

assert.ok(coldStartSrc.includes('<CorralMascot variant="sitting" height={64} />'), 'ColdStartHostCard.tsx must mount sitting mascot')
assert.ok(coldStartSrc.includes("t('workbench.coldStart.authSavePassword')"), 'ColdStartHostCard.tsx must use compact 3rd auth label')
assert.ok(i18nSrc.includes("'workbench.coldStart.authSavePassword': '保存登录密码'"), 'i18n.ts must define zh-CN authSavePassword')
assert.ok(i18nSrc.includes("'workbench.coldStart.authSavePassword': 'Save password'"), 'i18n.ts must define en authSavePassword')

const watermarkMounts = agentsChatSrc.match(/<CorralMascot variant="watermark" height=\{60\} className="agents-empty-mascot" \/>/g) ?? []
assert.equal(watermarkMounts.length, 2, 'AgentsChat.tsx must mount watermark mascot in exactly 2 quiet empty states')
assert.match(
  agentsChatSrc,
  /\{sessions !== null && missingKind === 'empty_sessions' && \(\s*<CorralMascot variant="watermark" height=\{60\} className="agents-empty-mascot" \/>\s*\)\}/,
  "AgentsChat.tsx must gate the second watermark on missingKind === 'empty_sessions' (not !held)",
)
assert.ok(
  termCss.includes('@media (max-height: 500px) { .agents-empty-mascot { display: none; } }'),
  'terminal.css must hide .agents-empty-mascot in short viewports (max-height: 500px)',
)

// Ensure error/reconnecting/ended missing states in AgentsChat.tsx never mount CorralMascot.
const nonEmptySection = agentsChatSrc.slice(
  agentsChatSrc.indexOf("if (missingKind === 'session_gone')"),
  agentsChatSrc.indexOf("if (missingKind === 'empty_tabs')"),
)
assert.ok(nonEmptySection.length > 100, 'could not locate non-empty missingKind branches in AgentsChat.tsx')
assert.ok(!nonEmptySection.includes('CorralMascot'), 'error/reconnecting/ended states must not mount CorralMascot')

// High-frequency no-go zones & untouched ui.tsx.
assert.ok(!convoSrc.includes('CorralMascot'), 'Conversation.tsx must never mount CorralMascot')
assert.ok(!newAgentSrc.includes('CorralMascot'), 'newAgent.tsx must never mount CorralMascot')
assert.ok(!uiSrc.includes('CorralMascot'), 'ui.tsx must remain untouched')

console.log('test-corral-mascot: ok')
