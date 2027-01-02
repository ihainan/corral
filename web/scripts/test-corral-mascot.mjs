import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const relPath = (rel) => fileURLToPath(new URL(rel, import.meta.url))
const readText = (rel) => readFileSync(relPath(rel), 'utf8')

// 0. Guard bundle budget: CorralMascot.tsx must stay tiny (< 4800 bytes) and dynamically load vector rigs.
const rawMascotFile = readText('../src/components/CorralMascot.tsx')
const rawPosesFile = readText('../src/components/corralMascotPoses.ts')

const mascotBytes = Buffer.byteLength(rawMascotFile, 'utf8')
assert.ok(mascotBytes < 4800, `CorralMascot.tsx must stay < 4800 bytes, got ${mascotBytes} bytes`)
assert.ok(
  rawMascotFile.includes("import('./corralMascotPoses')"),
  "CorralMascot.tsx must dynamically import('./corralMascotPoses')",
)
assert.doesNotMatch(
  rawMascotFile,
  /^import\s+(?!type\b)[^\n]*from\s+['"]\.\/corralMascotPoses['"]/m,
  'CorralMascot.tsx must not statically value-import ./corralMascotPoses',
)

// 1. Transpile both corralMascotPoses.ts and CorralMascot.tsx and verify articulated SVG rigs.
const { outputText: posesJs } = ts.transpileModule(rawPosesFile, {
  compilerOptions: {
    module: ts.ModuleKind.ESNext,
    target: ts.ScriptTarget.ES2022,
  },
})
const posesMod = await import(`data:text/javascript;base64,${Buffer.from(posesJs).toString('base64')}`)
assert.ok(
  posesMod.PERCH_RIG && posesMod.COVER_RIG && posesMod.PEEK_RIG && posesMod.CHIBI_RIG,
  'corralMascotPoses.ts must export PERCH_RIG, COVER_RIG, PEEK_RIG, and CHIBI_RIG',
)
assert.equal(posesMod.PERCH_RIG.viewBox, '0 0 512 498')
assert.equal(posesMod.CHIBI_RIG.viewBox, '0 0 414 512')
assert.equal(posesMod.COVER_RIG.eye, undefined, 'COVER_RIG must not define an open eye')
assert.ok(posesMod.PEEK_RIG.eye && typeof posesMod.PEEK_RIG.eye.cx === 'number', 'PEEK_RIG must define eye')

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

function collectElements(node, pred, acc = []) {
  if (!node || typeof node !== 'object') return acc
  if (pred(node)) acc.push(node)
  for (const child of node.props?.children ?? []) collectElements(child, pred, acc)
  return acc
}

const hasClass = (node, cls) =>
  typeof node.props?.className === 'string' && node.props.className.split(/\s+/).includes(cls)

const moods = ['alert', 'cover', 'peek', 'resting', 'petted']
const variants = [
  { variant: 'perch', height: 54, viewBox: '0 0 512 498', vw: 512, vh: 498 },
  { variant: 'chibi', height: 60, viewBox: '0 0 414 512', vw: 414, vh: 512 },
]

function assertSvgShell(tree, v, mood, customClass) {
  assert.equal(tree.type, 'svg', `${v.variant}/${mood}: root must be <svg>`)
  assert.equal(tree.props['aria-hidden'], 'true', `${v.variant}/${mood}: must set aria-hidden="true"`)
  assert.equal(tree.props.focusable, 'false', `${v.variant}/${mood}: must set focusable="false"`)
  assert.equal(tree.props['data-mascot'], v.variant, `${v.variant}/${mood}: must set data-mascot`)
  assert.equal(tree.props['data-mood'], mood, `${v.variant}/${mood}: must set data-mood`)
  assert.equal(tree.props.viewBox, v.viewBox, `${v.variant}/${mood}: viewBox mismatch`)
  assert.equal(tree.props.height, v.height, `${v.variant}/${mood}: height mismatch`)
  assert.equal(tree.props.width, Math.round((v.height * v.vw) / v.vh), `${v.variant}/${mood}: aspect-ratio width mismatch`)

  const classes = String(tree.props.className).split(/\s+/)
  assert.ok(classes.includes('corral-mascot'), `${v.variant}/${mood}: missing .corral-mascot`)
  assert.ok(classes.includes(`is-${v.variant}`), `${v.variant}/${mood}: missing .is-${v.variant}`)
  assert.ok(classes.includes(`mood-${mood}`), `${v.variant}/${mood}: missing .mood-${mood}`)
  if (customClass) assert.ok(classes.includes(customClass), `${v.variant}/${mood}: missing custom class ${customClass}`)

  assert.equal(collectElements(tree, (n) => n.type === 'rect').length, 0, `${v.variant}/${mood}: must be frameless (no <rect>)`)
}

function assertArticulatedRig(tree, variant, mood) {
  const topChildren = tree.props.children
  // Unwrap Fragment child returned by conditional branches.
  const layers = topChildren.length === 1 && topChildren[0].type === globalThis.__cmReact.Fragment
    ? topChildren[0].props.children
    : topChildren
  assert.ok(layers.length > 0, `${variant}/${mood}: expected non-empty SVG layers`)

  // Single bottom-most rim <g> before all filled shapes.
  const rimGroups = collectElements(tree, (n) => n.type === 'g' && hasClass(n, 'corral-mascot-rims'))
  assert.equal(rimGroups.length, 1, `${variant}/${mood}: must have exactly 1 bottom-most rim <g className="corral-mascot-rims">`)
  assert.equal(layers[0], rimGroups[0], `${variant}/${mood}: rim <g> must be the first (bottom-most) layer`)
  assert.equal(rimGroups[0].props.fill, 'none')
  assert.ok(String(rimGroups[0].props.stroke).includes('--mascot-rim'), `${variant}/${mood}: rim <g> must use --mascot-rim`)
  assert.equal(rimGroups[0].props.strokeWidth, 11)

  if (variant === 'perch' && mood === 'cover') {
    assert.equal(rimGroups[0].props.children.length, 2, 'perch/cover: rim layer must contain tails and bodySil (2 paths)')
    assert.equal(rimGroups[0].props.children[0].props.d, posesMod.COVER_RIG.tails, 'perch/cover: rim[0] must match COVER_RIG.tails')
    assert.equal(rimGroups[0].props.children[1].props.d, posesMod.COVER_RIG.bodySil, 'perch/cover: rim[1] must match COVER_RIG.bodySil')
    assert.ok(collectElements(tree, (n) => hasClass(n, 'cm-ribbon-tails')).length >= 2, 'perch/cover: must render ribbon rim + group (.cm-ribbon-tails)')
    assert.equal(collectElements(tree, (n) => n.type === 'circle').length, 0, 'perch/cover: must not render any open eye <circle>')
    return
  }

  if (variant === 'perch' && mood === 'peek') {
    assert.equal(rimGroups[0].props.children.length, 2, 'perch/peek: rim layer must contain tails and bodySil (2 paths)')
    assert.equal(rimGroups[0].props.children[0].props.d, posesMod.PEEK_RIG.tails, 'perch/peek: rim[0] must match PEEK_RIG.tails')
    assert.equal(rimGroups[0].props.children[1].props.d, posesMod.PEEK_RIG.bodySil, 'perch/peek: rim[1] must match PEEK_RIG.bodySil')
    assert.ok(collectElements(tree, (n) => hasClass(n, 'cm-ribbon-tails')).length >= 2, 'perch/peek: must render ribbon rim + group (.cm-ribbon-tails)')
    const circles = collectElements(tree, (n) => n.type === 'circle')
    const peekEyes = collectElements(tree, (n) => n.type === 'circle' && hasClass(n, 'cm-peek-eye'))
    assert.equal(circles.length, 1, 'perch/peek: must render exactly 1 <circle>')
    assert.equal(peekEyes.length, 1, 'perch/peek: must render exactly 1 .cm-peek-eye <circle>')
    assert.ok(String(peekEyes[0].props.fill).includes('--mascot-white'))
    return
  }

  // Both eye states (open circle + arc path) must be present for CSS mood toggling.
  const eyeOpen = collectElements(tree, (n) => n.type === 'circle' && hasClass(n, 'cm-eye-open'))
  const eyeArc = collectElements(tree, (n) => n.type === 'path' && hasClass(n, 'cm-eye-arc'))
  assert.equal(eyeOpen.length, 1, `${variant}/${mood}: must render 1 .cm-eye-open <circle>`)
  assert.equal(eyeArc.length, 1, `${variant}/${mood}: must render 1 .cm-eye-arc <path>`)
  assert.ok(String(eyeOpen[0].props.fill).includes('--mascot-white'))
  assert.ok(String(eyeArc[0].props.stroke).includes('--mascot-white'))

  if (variant === 'perch') {
    assert.ok(collectElements(tree, (n) => hasClass(n, 'cm-ear-up')).length >= 2, 'perch: must render ear rim + fill (.cm-ear-up)')
    assert.ok(collectElements(tree, (n) => hasClass(n, 'cm-ribbon-tails')).length >= 2, 'perch: must render ribbon rim + group (.cm-ribbon-tails)')
    assert.equal(collectElements(tree, (n) => hasClass(n, 'cm-arm-up')).length, 0, 'perch: deprecated .cm-arm-up must be removed')
    assert.equal(collectElements(tree, (n) => n.type === 'g' && hasClass(n, 'cm-paw-down')).length, 1, 'perch: must render .cm-paw-down group')
    assert.equal(rimGroups[0].props.children.length, 4, 'perch: rim layer must contain ear, ribbon, body, and paw-down silhouettes')
  } else {
    assert.ok(collectElements(tree, (n) => hasClass(n, 'cm-ear-up')).length >= 2, 'chibi: must render ear rim + fill (.cm-ear-up)')
    assert.ok(collectElements(tree, (n) => hasClass(n, 'cm-ribbon-tails')).length >= 2, 'chibi: must render ribbon rim + group (.cm-ribbon-tails)')
    assert.equal(collectElements(tree, (n) => n.type === 'g' && hasClass(n, 'cm-chibi-tail')).length, 1, 'chibi: must render .cm-chibi-tail group')
    assert.equal(rimGroups[0].props.children.length, 4, 'chibi: rim layer must contain ear, tail, ribbon, and body silhouettes')
  }
}

// 1a. Pre-load placeholder renders exact width/height/viewBox with 0 paths (zero CLS).
primeMascotPosesForTest(null)
for (const v of variants) {
  for (const mood of moods) {
    const tree = CorralMascot({ variant: v.variant, mood, height: v.height, className: 'custom-cls' })
    assertSvgShell(tree, v, mood, 'custom-cls')
    assert.equal(collectElements(tree, (n) => n.type === 'path').length, 0, `${v.variant}/${mood}: pre-load must have 0 paths`)
  }
}

// 1b. Passing _poses directly renders full articulated rigs across all 5 moods.
for (const v of variants) {
  for (const mood of moods) {
    const tree = CorralMascot({ variant: v.variant, mood, height: v.height, _poses: posesMod })
    assertSvgShell(tree, v, mood)
    assertArticulatedRig(tree, v.variant, mood)
  }
}

// 1c. Priming cache renders full articulated rigs synchronously without _poses prop.
primeMascotPosesForTest(posesMod)
for (const v of variants) {
  const tree = CorralMascot({ variant: v.variant, height: v.height })
  assertSvgShell(tree, v, 'alert')
  assertArticulatedRig(tree, v.variant, 'alert')
}

// Default props check (mood='alert', height=54).
{
  const def = CorralMascot({ variant: 'perch' })
  assert.equal(def.props.height, 54)
  assert.equal(def.props.width, Math.round((54 * 512) / 498))
  assert.equal(def.props['data-mood'], 'alert')
}

// 2. Verify --mascot-* tokens & motion/reduced-motion CSS in app.css and terminal.css.
const requiredTokens = [
  '--mascot-white',
  '--mascot-rim',
  '--mascot-coat',
  '--mascot-scarf',
  '--mascot-scarf-dark',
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
assert.ok(!appCss.includes('.cm-arm-up'), 'app.css must remove deprecated .cm-arm-up rules')
assert.ok(appCss.includes('@keyframes cm-shy-duck'), 'app.css must define @keyframes cm-shy-duck')
assert.ok(appCss.includes('@keyframes cm-peek-pop'), 'app.css must define @keyframes cm-peek-pop')
assert.ok(appCss.includes('.corral-mascot.is-perch.mood-cover'), 'app.css must animate cover mood via cm-shy-duck')
assert.ok(appCss.includes('.corral-mascot.mood-peek .cm-peek-eye'), 'app.css must animate peek eye via cm-peek-pop')
assert.ok(
  appCss.includes('.auth-perch { animation: cm-perch-in 0.32s cubic-bezier(0.22, 1.1, 0.36, 1) backwards; }'),
  'app.css must mount cm-perch-in on .auth-perch with backwards fill-mode',
)
assert.ok(
  !appCss.includes('.corral-mascot.is-perch { animation: cm-perch-in'),
  'app.css must not bind cm-perch-in on .corral-mascot.is-perch so mood switches never replay entrance',
)
assert.ok(appCss.includes('@media (prefers-reduced-motion: reduce)'), 'app.css must honor prefers-reduced-motion: reduce')
assert.ok(appCss.includes('@media (prefers-reduced-motion: no-preference)'), 'app.css must gate ambient animations on no-preference')
assert.ok(appCss.includes('.auth-perch'), 'app.css must style .auth-perch')
assert.ok(appCss.includes('.about-mascot-btn'), 'app.css must style .about-mascot-btn')

assert.ok(termCss.includes('.cold-start-stage'), 'terminal.css must style .cold-start-stage')
assert.ok(termCss.includes('.cold-start-perch'), 'terminal.css must style .cold-start-perch')
assert.ok(termCss.includes('@keyframes cm-term-perch-in'), 'terminal.css must define @keyframes cm-term-perch-in')
assert.ok(
  termCss.includes('animation: cm-term-perch-in 0.32s cubic-bezier(0.22, 1.1, 0.36, 1) backwards;'),
  'terminal.css must mount cm-term-perch-in on perch wrappers with backwards fill-mode',
)
assert.ok(termCss.includes('.agents-empty-card-wrap'), 'terminal.css must style .agents-empty-card-wrap')
assert.ok(termCss.includes('.agents-empty-perch'), 'terminal.css must style .agents-empty-perch')
assert.ok(termCss.includes('@media (max-height: 500px)'), 'terminal.css must hide empty perch in short viewports (max-height: 500px)')
assert.match(termCss, /@media \(max-height: 500px\)[\s\S]*?\.agents-empty-perch\s*\{\s*display:\s*none;/, 'terminal.css must hide .agents-empty-perch under max-height: 500px')

// 3. Verify 4 approved touchpoints, password cover/peek wiring, and no-go zones.
const authSrc = readText('../src/pages/Auth.tsx')
const appSrc = readText('../src/app.tsx')
const inboxSrc = readText('../src/terminal/FocusInboxView.tsx')
const coldStartSrc = readText('../src/components/ColdStartHostCard.tsx')
const agentsChatSrc = readText('../src/pages/AgentsChat.tsx')
const settingsSrc = readText('../src/pages/Settings.tsx')
const i18nSrc = readText('../src/i18n.ts')
const convoSrc = readText('../src/terminal/Conversation.tsx')
const newAgentSrc = readText('../src/terminal/newAgent.tsx')
const uiSrc = readText('../src/components/ui.tsx')

// Touchpoint 1: Auth.tsx perch + cover/peek password wiring + mobile BrandMark fallback.
assert.ok(authSrc.includes('<CorralMascot variant="perch" mood={mascotMood} height={54} />'), 'Auth.tsx must mount perched mascot with mood')
assert.ok(authSrc.includes('<BrandMark className="brand-mark auth-mobile-mark" />'), 'Auth.tsx must keep mobile-only BrandMark')
assert.ok(authSrc.includes('onSecretStateChange'), 'Auth.tsx PasswordInput must report focus/shown state')
assert.ok(authSrc.includes("'peek'") && authSrc.includes("'cover'"), 'Auth.tsx must compute cover/peek mascot moods')

// Touchpoint 2: ColdStartHostCard.tsx top-right perch + #cs-pass & #cs-key-pass cover/peek wiring + restored Server icon.
assert.ok(coldStartSrc.includes('<CorralMascot variant="perch" mood={coldMascotMood} height={54} />'), 'ColdStartHostCard.tsx must mount perched mascot with coldMascotMood')
assert.ok(coldStartSrc.includes('<Server size={16} aria-hidden="true" />'), 'ColdStartHostCard.tsx must restore Server icon in guide header')
assert.ok(!coldStartSrc.includes('cold-start-rail-mascot'), 'ColdStartHostCard.tsx must remove old rail mascot')
assert.ok(coldStartSrc.includes('id="cs-pass"') && coldStartSrc.includes('setPassFocused(true)') && coldStartSrc.includes('setPassFocused(false)'), 'ColdStartHostCard.tsx must track focus on #cs-pass')
assert.ok(coldStartSrc.includes('id="cs-key-pass"') && coldStartSrc.includes('setImportPassFocused(true)') && coldStartSrc.includes('setImportPassFocused(false)'), 'ColdStartHostCard.tsx must track focus on #cs-key-pass')
assert.ok(coldStartSrc.includes("t('workbench.coldStart.authSavePassword')"), 'ColdStartHostCard.tsx must keep compact 3rd auth label')

// Touchpoint 3: AgentsChat.tsx 2 quiet empty-stage perched cards; never in error/reconnecting/ended/loading states.
const emptyPerchMounts = agentsChatSrc.match(/<CorralMascot variant="perch" mood="resting" height=\{48\} \/>/g) ?? []
assert.equal(emptyPerchMounts.length, 2, 'AgentsChat.tsx must mount resting perched mascot in exactly 2 quiet empty states')
assert.ok(agentsChatSrc.includes('isQuietEmptySessions = sessions !== null && missingKind === \'empty_sessions\''), 'AgentsChat.tsx must gate empty_sessions perch strictly on empty_sessions')

const nonEmptySection = agentsChatSrc.slice(
  agentsChatSrc.indexOf("if (missingKind === 'session_gone')"),
  agentsChatSrc.indexOf("if (missingKind === 'empty_tabs')"),
)
assert.ok(nonEmptySection.length > 100, 'could not locate non-empty missingKind branches in AgentsChat.tsx')
assert.ok(!nonEmptySection.includes('CorralMascot'), 'error/reconnecting/ended states must not mount CorralMascot')

// Touchpoint 4: Settings.tsx About interactive pet-to-wag chibi card + i18n keys.
assert.ok(settingsSrc.includes('<AboutMascotHero />'), 'Settings.tsx about section must render AboutMascotHero')
assert.ok(settingsSrc.includes('<CorralMascot variant="chibi" mood={petted ? \'petted\' : \'alert\'} height={60} />'), 'Settings.tsx must mount interactive chibi mascot')
assert.ok(i18nSrc.includes("'settings.about.petMascot'"), 'i18n.ts must define settings.about.petMascot')
assert.ok(i18nSrc.includes("'settings.about.petHint': '点击小牧羊犬摸摸头'"), 'i18n.ts must define zh-CN petHint')
assert.ok(i18nSrc.includes("'settings.about.petHint': 'Click the sheepdog to pet'"), 'i18n.ts must define en petHint')
assert.ok(i18nSrc.includes("'settings.about.pettedHint': '收到，正在看护你的智能体'"), 'i18n.ts must define zh-CN pettedHint')
assert.ok(i18nSrc.includes("'settings.about.pettedHint': 'Happy to watch over your agents'"), 'i18n.ts must define en pettedHint')

// Touchpoint 5: NewAgentDraftPane (tab mode, non-subagent only) centered chibi mascot above Zone 1.
assert.ok(newAgentSrc.includes('new-agent-draft-mascot-row'), 'newAgent.tsx must render .new-agent-draft-mascot-row in draft tab')
assert.match(
  newAgentSrc,
  /<CorralMascot[\s\S]*?variant="chibi"[\s\S]*?height=\{72\}/,
  'newAgent.tsx must mount <CorralMascot variant="chibi" ... height={72} />',
)
const draftTabStart = newAgentSrc.indexOf("isDraftComposer ? (\n            <div className=\"new-agent-draft-body\">")
const modalBranchStart = newAgentSrc.indexOf(') : parent ? (', draftTabStart)
assert.ok(draftTabStart !== -1 && modalBranchStart > draftTabStart, 'could not locate draft tab vs modal branches in newAgent.tsx')
const draftTabSection = newAgentSrc.slice(draftTabStart, modalBranchStart)
const modalSection = newAgentSrc.slice(modalBranchStart)
assert.equal((draftTabSection.match(/<CorralMascot\b/g) ?? []).length, 1, 'newAgent.tsx draft tab must mount exactly 1 CorralMascot')
assert.match(draftTabSection, /mode === 'tab' && !noneInstalled && \(\s*<div className="new-agent-draft-mascot-row">/, 'newAgent.tsx must only mount CorralMascot in tab mode (not mobile composerSheet)')
assert.ok(!modalSection.includes('new-agent-draft-mascot-row'), 'modal/subagent NewAgentDialog must NOT render .new-agent-draft-mascot-row')
assert.ok(!modalSection.includes('<CorralMascot'), 'modal/subagent NewAgentDialog must NOT mount CorralMascot')
assert.ok(termCss.includes('.new-agent-draft-mascot-row'), 'terminal.css must style .new-agent-draft-mascot-row')
assert.match(
  termCss,
  /@media \(max-height: 540px\)[\s\S]*?\.new-agent-draft-mascot-row\s*\{\s*display:\s*none;/,
  'terminal.css must hide .new-agent-draft-mascot-row under max-height: 540px',
)

// Cleaned-up & high-frequency no-go zones (no CorralMascot allowed!).
assert.ok(!inboxSrc.includes('CorralMascot'), 'FocusInboxView.tsx must NOT mount CorralMascot')
assert.ok(inboxSrc.includes('<Inbox size={22} strokeWidth={1.5} aria-hidden="true" className="wb-inbox-empty-ico" />'), 'FocusInboxView.tsx must restore Inbox icon')
assert.ok(!appSrc.includes('CorralMascot'), 'app.tsx must NOT mount CorralMascot')
assert.ok(appSrc.includes('<BrandMark />'), 'app.tsx must keep BrandMark')
assert.ok(!convoSrc.includes('CorralMascot'), 'Conversation.tsx must never mount CorralMascot')
assert.ok(!uiSrc.includes('CorralMascot'), 'ui.tsx must remain untouched')

console.log(`test-corral-mascot: ok (CorralMascot.tsx = ${mascotBytes} bytes)`)
