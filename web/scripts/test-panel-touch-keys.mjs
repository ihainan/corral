import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function findAll(node, pred, out = []) {
  if (!node || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const c of node) findAll(c, pred, out)
    return out
  }
  if (pred(node)) out.push(node)
  if (node.props && 'children' in node.props) findAll(node.props.children, pred, out)
  return out
}

// ============================================================================
// 1. PanelTouchKeys component: 8 keys, exact 3-group order, arrow icons,
//    preserved ANSI sequences, zh/en labels, dark/light theme classes.
// ============================================================================
{
  const src = readSrc('../src/terminal/panelTouchKeys.tsx')
  const stripped = src
    .replace(/^import\s+[\s\S]*?from\s+['"][^'"]+['"]\s*$/gm, '')
    .replace(/\bexport\s+/g, '')
  const js = ts.transpileModule(stripped, {
    compilerOptions: {
      module: ts.ModuleKind.None,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  }).outputText

  const iconOf = (name) => {
    const fn = (props) => React.createElement('svg', { 'data-icon': name, ...props })
    Object.defineProperty(fn, 'name', { value: name })
    return fn
  }

  let lang = 'zh'
  const t = (key, vars = {}) => {
    const dict =
      lang === 'zh'
        ? { 'term.keys': '按键', 'panel.sendKey': '把 {key} 发给 {who}' }
        : { 'term.keys': 'Keys', 'panel.sendKey': 'Send {key} to {who}' }
    return (dict[key] ?? key).replace(/\{(\w+)\}/g, (_, k) => String(vars[k] ?? ''))
  }

  const mod = new Function(
    'env',
    `with (env) {\n${js}\nreturn { TOUCH_KEYS, TOUCH_KEY_GROUPS, PanelTouchKeys }\n}`,
  )({
    React,
    ArrowUp: iconOf('ArrowUp'),
    ArrowDown: iconOf('ArrowDown'),
    ArrowLeft: iconOf('ArrowLeft'),
    ArrowRight: iconOf('ArrowRight'),
    t,
  })

  // Exact 8 keys, no additions or removals, exact ANSI sequences preserved.
  assert.equal(mod.TOUCH_KEYS.length, 8, 'expected exactly 8 touch keys')
  assert.deepEqual(
    mod.TOUCH_KEYS.map((k) => [k.id, k.label, k.seq]),
    [
      ['esc', 'Esc', '\x1b'],
      ['tab', 'Tab', '\t'],
      ['up', '↑', '\x1b[A'],
      ['down', '↓', '\x1b[B'],
      ['left', '←', '\x1b[D'],
      ['right', '→', '\x1b[C'],
      ['space', 'Space', ' '],
      ['enter', 'Enter', '\r'],
    ],
  )

  // Three groups: left (Esc, Tab), arrows (up, down, left, right), right (Space, Enter).
  assert.deepEqual(
    mod.TOUCH_KEY_GROUPS.map((g) => [g.id, g.keys.map((k) => k.id)]),
    [
      ['left', ['esc', 'tab']],
      ['arrows', ['up', 'down', 'left', 'right']],
      ['right', ['space', 'enter']],
    ],
  )

  // Render in dark mode (zh) and verify structure, icons, labels, and callbacks.
  const pressed = []
  const darkTree = mod.PanelTouchKeys({
    who: 'Claude Code',
    dark: true,
    onPress: (id, seq) => pressed.push([id, seq]),
  })
  assert.equal(darkTree.props.role, 'toolbar')
  assert.equal(darkTree.props['aria-label'], '按键')
  assert.match(darkTree.props.className, /\bconvo-panelwin-keys\b/)
  assert.match(darkTree.props.className, /\bterm-vars\b/)
  assert.match(darkTree.props.className, /\bdark\b/)

  const groups = findAll(darkTree, (el) => el.type === 'div' && el.props.className?.includes('convo-panelwin-keygrp'))
  assert.deepEqual(
    groups.map((g) => g.props['data-group']),
    ['left', 'arrows', 'right'],
  )
  assert.match(groups[1].props.className, /\bis-arrows\b/)

  const buttons = findAll(darkTree, (el) => el.type === 'button' && el.props.className === 'convo-panelwin-key')
  assert.equal(buttons.length, 8, 'expected 8 rendered key buttons')
  assert.deepEqual(
    buttons.map((b) => b.props['data-key']),
    ['esc', 'tab', 'up', 'down', 'left', 'right', 'space', 'enter'],
  )

  // Arrow keys render icons (not text arrows); text keys keep English keycap labels.
  const byKey = Object.fromEntries(buttons.map((b) => [b.props['data-key'], b]))
  for (const [id, iconName] of [
    ['up', 'ArrowUp'],
    ['down', 'ArrowDown'],
    ['left', 'ArrowLeft'],
    ['right', 'ArrowRight'],
  ]) {
    const face = byKey[id].props.children
    assert.equal(typeof face, 'object', `${id} must render an icon element, not raw text`)
    assert.equal(face.type.name, iconName, `${id} must render ${iconName}`)
    assert.equal(face.props['aria-hidden'], 'true')
  }
  for (const [id, text] of [
    ['esc', 'Esc'],
    ['tab', 'Tab'],
    ['space', 'Space'],
    ['enter', 'Enter'],
  ]) {
    assert.equal(byKey[id].props.children, text, `${id} must keep English keycap label ${text}`)
  }

  // Pressing every button emits exact (id, seq).
  for (const b of buttons) b.props.onClick()
  assert.deepEqual(pressed, [
    ['esc', '\x1b'],
    ['tab', '\t'],
    ['up', '\x1b[A'],
    ['down', '\x1b[B'],
    ['left', '\x1b[D'],
    ['right', '\x1b[C'],
    ['space', ' '],
    ['enter', '\r'],
  ])

  // Render in light mode (en) and verify English labels + light theme class + custom chromeStyle.
  lang = 'en'
  const lightStyle = { '--term-chrome': '#eee8d5', '--term-key': '#fdf6e3' }
  const lightTree = mod.PanelTouchKeys({
    who: 'Claude Code',
    dark: false,
    chromeStyle: lightStyle,
    onPress: () => {},
  })
  assert.equal(lightTree.props['aria-label'], 'Keys')
  assert.match(lightTree.props.className, /\bterm-vars\b/)
  assert.match(lightTree.props.className, /\blight\b/)
  assert.deepEqual(lightTree.props.style, lightStyle)
  const lightBtns = findAll(lightTree, (el) => el.type === 'button' && el.props.className === 'convo-panelwin-key')
  assert.equal(lightBtns[0].props['aria-label'], 'Send Esc to Claude Code')
  assert.equal(lightBtns[2].props['aria-label'], 'Send ↑ to Claude Code')
  assert.equal(lightBtns[6].props['aria-label'], 'Send Space to Claude Code')
}

// ============================================================================
// 2. PaneTerminal & PanelWindow integration: touch-only visibility on desktop
//    and terminal theme propagation (dark terminal vs light terminal scheme).
// ============================================================================
{
  const paneSrc = readSrc('../src/terminal/PaneTerminal.tsx')
  assert.match(paneSrc, /const keyBar = isCoarse\(\)/, 'PaneTerminal must keep desktop non-touch hidden via isCoarse()')
  assert.match(paneSrc, /<PanelTouchKeys[\s\S]*dark=\{mainScheme \? mainScheme\.dark : true\}/, 'PaneTerminal must pass terminal scheme dark flag')
  assert.match(paneSrc, /chromeStyle=\{mainScheme \? \(chromeVars\(mainScheme\) as CSSProperties\) : undefined\}/, 'PaneTerminal must pass chromeVars for main terminal scheme')

  const panelSrc = readSrc('../src/terminal/PanelWindow.tsx')
  assert.match(panelSrc, /const keyBar = isCoarse\(\) \|\| \(!!live && !live\.bare\)/, 'PanelWindow must hide desktop virtual keyBar in bare Right Dock terminal while keeping touch/inline live keyBar')
  assert.match(panelSrc, /<PanelTouchKeys[\s\S]*compact=\{!isCoarse\(\)\}/, 'PanelWindow must pass compact={!isCoarse()} to PanelTouchKeys')

  const i18nSrc = readSrc('../src/i18n.ts')
  assert.ok((i18nSrc.match(/'panel\.sendKey':/g) ?? []).length >= 2, 'panel.sendKey must exist in both zh and en')
  assert.ok((i18nSrc.match(/'term\.keys':/g) ?? []).length >= 2, 'term.keys must exist in both zh and en')
}

// ============================================================================
// 3. CSS verification: single-row layout, >= 40px touch target height (~44px bar),
//    grouped spacing, Space wider, 390px single-row fit, safe-area, press feedback.
// ============================================================================
{
  const css = readSrc('../src/styles/terminal.css')

  function readRule(text, selector) {
    const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    const m = new RegExp(`(?:^|\\n)\\s*${escaped}\\s*\\{([^}]*)\\}`).exec(text)
    assert.ok(m, `expected CSS rule for ${selector}`)
    return m[1]
  }

  function readMediaBlock(text, query, needle) {
    const at = text.indexOf(needle)
    assert.ok(at >= 0, `expected ${needle} in terminal.css`)
    const idx = text.lastIndexOf(query, at)
    assert.ok(idx >= 0, `expected ${query} enclosing ${needle} in terminal.css`)
    const open = text.indexOf('{', idx)
    let depth = 0
    for (let i = open; i < text.length; i++) {
      if (text[i] === '{') depth++
      else if (text[i] === '}') {
        depth--
        if (depth === 0) return text.slice(open + 1, i)
      }
    }
    assert.fail(`unclosed media block for ${query}`)
  }

  const numProp = (body, prop) => {
    const m = new RegExp(`(?:^|[;\\s])${prop}\\s*:\\s*(\\d+(?:\\.\\d+)?)px`).exec(body)
    assert.ok(m, `expected ${prop} in rule: ${body}`)
    return Number(m[1])
  }

  // Bar uses terminal chrome tokens and sits flush with terminal bottom.
  const barRule = readRule(css, '.convo-panelwin-keys')
  assert.match(barRule, /background:\s*var\(--term-chrome\)/)
  assert.match(barRule, /border-top:\s*1px solid var\(--term-line\)/)

  // Single-row layout with internal horizontal scroll fallback (never wraps to 2 rows).
  const rowRule = readRule(css, '.convo-panelwin-keyrow')
  assert.match(rowRule, /flex-wrap:\s*nowrap/)
  assert.match(rowRule, /overflow-x:\s*auto/)
  assert.match(rowRule, /overscroll-behavior-x:\s*contain/)
  const outerGap = numProp(rowRule, 'gap')

  const grpRule = readRule(css, '.convo-panelwin-keygrp')
  const arrowGrpRule = readRule(css, '.convo-panelwin-keygrp.is-arrows')
  const grpGap = numProp(grpRule, 'gap')
  const arrowGap = numProp(arrowGrpRule, 'gap')
  assert.ok(arrowGap < grpGap && grpGap < outerGap, `expected arrowGap (${arrowGap}) < grpGap (${grpGap}) < outerGap (${outerGap})`)

  // Touch target height >= 40px and compact total bar height (~44-48px without safe-area).
  const keyRule = readRule(css, '.convo-panelwin-key')
  const keyH = numProp(keyRule, 'height')
  const keyMinH = numProp(keyRule, 'min-height')
  assert.ok(keyH >= 40, `expected touch key height >= 40px, got ${keyH}px`)
  assert.ok(keyMinH >= 40, `expected touch key min-height >= 40px, got ${keyMinH}px`)
  assert.match(keyRule, /border:\s*0\b/, 'keycaps must not use heavy borders')
  assert.match(keyRule, /border-radius:\s*var\(--r-sm\)/, 'keycaps should use small rounded corners')

  const barPadY = numProp(barRule, 'padding')
  const rowPadY = numProp(rowRule, 'padding')
  const barTotalH = keyH + (barPadY + rowPadY) * 2
  assert.ok(barTotalH >= 42 && barTotalH <= 50, `expected compact single-row bar height around 44px, got ${barTotalH}px`)

  // Active press feedback (color + subtle press-down).
  const activeRule = readRule(css, '.convo-panelwin-key:active')
  assert.match(activeRule, /background:\s*var\(--term-key-active/)
  assert.match(activeRule, /transform:\s*translateY\(1px\)/)

  // Space is wider than Esc/Tab and arrows across breakpoints.
  const keyMinW = numProp(keyRule, 'min-width')
  const arrowKeyRule = readRule(css, '.convo-panelwin-keygrp.is-arrows .convo-panelwin-key')
  const arrowMinW = numProp(arrowKeyRule, 'min-width')
  const spaceRule = readRule(css, ".convo-panelwin-key[data-key='space']")
  const spaceMinW = numProp(spaceRule, 'min-width')
  assert.ok(spaceMinW > keyMinW && spaceMinW > arrowMinW, `expected Space (${spaceMinW}px) wider than standard (${keyMinW}px) and arrow (${arrowMinW}px) keys`)

  // Safe-area bottom inset on main terminal view (and cleared under wb-on / kb-open).
  const mainBarRule = readRule(css, '.convo-panelwin.is-main .convo-panelwin-keys')
  assert.match(mainBarRule, /env\(safe-area-inset-bottom/)
  assert.match(css, /\.term-root\.wb-on\s+\.convo-panelwin\.is-main\s+\.convo-panelwin-keys[\s\S]*padding-bottom:\s*\d+px/)

  // 390px phone portrait single-row width fit check.
  const narrow = readMediaBlock(css, '@media (max-width: 520px)', '.convo-panelwin-keyrow { gap: 8px; }')
  const narrowBarPadX = Number(/\.convo-panelwin-keys\s*\{[^}]*padding:\s*\d+px\s+(\d+)px/.exec(narrow)?.[1])
  const narrowOuterGap = numProp(readRule(narrow, '.convo-panelwin-keyrow'), 'gap')
  const narrowGrpGap = numProp(readRule(narrow, '.convo-panelwin-keygrp'), 'gap')
  const narrowArrowGap = numProp(readRule(narrow, '.convo-panelwin-keygrp.is-arrows'), 'gap')
  const narrowStdW = numProp(readRule(narrow, '.convo-panelwin-key'), 'min-width')
  const narrowArrowW = numProp(readRule(narrow, '.convo-panelwin-keygrp.is-arrows .convo-panelwin-key'), 'min-width')
  const narrowSpaceW = numProp(readRule(narrow, ".convo-panelwin-key[data-key='space']"), 'min-width')
  const narrowEnterW = numProp(readRule(narrow, ".convo-panelwin-key[data-key='enter']"), 'min-width')

  assert.ok(narrowArrowGap < narrowGrpGap && narrowGrpGap < narrowOuterGap, 'narrow mode must preserve group spacing hierarchy')
  assert.ok(narrowSpaceW > narrowStdW && narrowSpaceW > narrowArrowW, 'narrow mode Space must stay wider than standard/arrow keys')

  const totalPhoneWidth =
    narrowBarPadX * 2 +
    (narrowStdW * 2 + narrowGrpGap) +
    (narrowArrowW * 4 + narrowArrowGap * 3) +
    (narrowSpaceW + narrowEnterW + narrowGrpGap) +
    narrowOuterGap * 2
  assert.ok(totalPhoneWidth <= 390, `expected all 8 keys to fit in one row on 390px phone, got ${totalPhoneWidth}px`)
}

console.log('panelTouchKeys: all tests passed')
