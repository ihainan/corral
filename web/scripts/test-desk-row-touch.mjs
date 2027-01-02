import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const wbFile = ts.createSourceFile('workbench.tsx', readSrc('../src/workbench.tsx'), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)

const extractFns = (names) =>
  names
    .map((name) => {
      const node = wbFile.statements.find((s) => ts.isFunctionDeclaration(s) && s.name?.text === name)
      assert.ok(node, `expected ${name} in workbench.tsx`)
      return node.getText(wbFile)
    })
    .join('\n')

const { outputText } = ts.transpileModule(
  extractFns(['isTouchPointerType', 'shouldActivateDeskRowOnClick', 'shouldActivateDeskRowOnDoubleClick']),
  { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
)
const { isTouchPointerType, shouldActivateDeskRowOnClick, shouldActivateDeskRowOnDoubleClick } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

const mkTarget = (matchedSelectors = []) => ({
  closest(sel) {
    const parts = sel.split(',').map((s) => s.trim())
    return matchedSelectors.some((m) => parts.includes(m)) ? {} : null
  },
})

// 1. Per-interaction pointerType overrides coarse fallback.
assert.equal(isTouchPointerType('touch', false), true)
assert.equal(isTouchPointerType('pen', false), true)
assert.equal(isTouchPointerType('mouse', true), false)
assert.equal(isTouchPointerType('', true), true)
assert.equal(isTouchPointerType(null, true), true)
assert.equal(isTouchPointerType(undefined, false), false)

// 2. Touch/pen input activates on single-click and suppresses double-click, regardless of coarse media.
for (const pt of ['touch', 'pen']) {
  assert.equal(shouldActivateDeskRowOnClick(mkTarget([]), true, pt), true)
  assert.equal(shouldActivateDeskRowOnClick(mkTarget([]), false, pt), true)
  assert.equal(shouldActivateDeskRowOnDoubleClick(true, pt), false)
  assert.equal(shouldActivateDeskRowOnDoubleClick(false, pt), false)
}

// 3. Mouse input on a coarse tablet keeps mouse semantics: single-click selects, double-click activates.
assert.equal(shouldActivateDeskRowOnClick(mkTarget([]), true, 'mouse'), false)
assert.equal(shouldActivateDeskRowOnDoubleClick(true, 'mouse'), true)
assert.equal(shouldActivateDeskRowOnClick(mkTarget([]), false, 'mouse'), false)
assert.equal(shouldActivateDeskRowOnDoubleClick(false, 'mouse'), true)

// 4. Fallback when pointerType is unavailable uses coarse.
assert.equal(shouldActivateDeskRowOnClick(mkTarget([]), true, null), true)
assert.equal(shouldActivateDeskRowOnClick(null, true), true)
assert.equal(shouldActivateDeskRowOnDoubleClick(true, null), false)
assert.equal(shouldActivateDeskRowOnClick(mkTarget([]), false, null), false)
assert.equal(shouldActivateDeskRowOnDoubleClick(false, null), true)

// 5. Touch tap on menu cell, menu items, buttons, links, or form controls does NOT activate.
for (const hit of ['.desk-col-menu', '[role="menu"]', '[role="menuitem"]', 'button', 'a', 'input', 'select', 'textarea', 'label']) {
  assert.equal(
    shouldActivateDeskRowOnClick(mkTarget([hit]), true, 'touch'),
    false,
    `expected touch tap on ${hit} not to activate row`,
  )
}

// 6. Verify Recordings.tsx records pointerdown pointerType and gates both click and dblclick by input type,
// and Hosts.tsx supports both the desktop Master-Detail desk-table (>= 900px) and mobile grouped hosts-row-hit list (< 900px).
const hostsSrc = readSrc('../src/pages/Hosts.tsx')
assert.match(hostsSrc, /className="hosts-row-hit"/, 'Hosts.tsx keeps mobile grouped hosts-row-hit list')
assert.match(hostsSrc, /className="desk-table hosts-desk-table"/, 'Hosts.tsx renders desktop Master-Detail desk-table')
assert.match(hostsSrc, /className="hosts-col-actions"[\s\S]*?onClick=\{\(e\) => e\.stopPropagation\(\)\}[\s\S]*?onDoubleClick=\{\(e\) => e\.stopPropagation\(\)\}/, 'Hosts.tsx desk-table action cell stops click and dblclick propagation')

const recSrc = readSrc('../src/pages/Recordings.tsx')
assert.match(recSrc, /title=\{t\(coarse \? 'rec\.rowHintTouch' : 'rec\.rowHint'\)\}/)
assert.match(recSrc, /onPointerDown=\{\(e\) => \{\s*rowPointerType\.current = e\.pointerType \|\| null\s*\}\}/)
assert.match(recSrc, /shouldActivateDeskRowOnClick\(e\.target, coarse, pt\)/)
assert.match(recSrc, /shouldActivateDeskRowOnDoubleClick\(coarse, pt\)/)
assert.match(recSrc, /<td className="desk-col-menu" onClick=\{\(e\) => e\.stopPropagation\(\)\} onDoubleClick=\{\(e\) => e\.stopPropagation\(\)\}>/)

// 7. End-to-end simulation of Hosts row on a tablet (coarse = true) switching between finger and mouse.
{
  const runHostRow = ({ coarse, busyHost = null }) => {
    const calls = { sel: [], connect: [] }
    let rowPointerType = null
    const h = { id: 42 }
    const onPointerDown = (e) => {
      rowPointerType = e.pointerType || null
    }
    const onRowClick = (e) => {
      calls.sel.push(h.id)
      const pt = e.nativeEvent?.pointerType || rowPointerType
      if (shouldActivateDeskRowOnClick(e.target, coarse, pt) && busyHost !== h.id) calls.connect.push(h.id)
    }
    const onRowDoubleClick = (e) => {
      const pt = e.nativeEvent?.pointerType || rowPointerType
      if (shouldActivateDeskRowOnDoubleClick(coarse, pt) && busyHost !== h.id) calls.connect.push(h.id)
    }
    const onMenuCellClick = (e) => {
      e.stopped = true
    }
    return { calls, onPointerDown, onRowClick, onRowDoubleClick, onMenuCellClick }
  }

  // Finger tap on tablet connects on single-click; subsequent dblclick does not double-connect.
  const tTouch = runHostRow({ coarse: true })
  tTouch.onPointerDown({ pointerType: 'touch' })
  tTouch.onRowClick({ target: mkTarget([]), nativeEvent: {} })
  tTouch.onRowDoubleClick({ nativeEvent: {} })
  assert.deepEqual(tTouch.calls, { sel: [42], connect: [42] })

  // Mouse/trackpad attached to the same coarse tablet: single-click only selects, double-click connects.
  const tMouse = runHostRow({ coarse: true })
  tMouse.onPointerDown({ pointerType: 'mouse' })
  tMouse.onRowClick({ target: mkTarget([]), nativeEvent: {} })
  assert.deepEqual(tMouse.calls, { sel: [42], connect: [] })
  tMouse.onPointerDown({ pointerType: 'mouse' })
  tMouse.onRowClick({ target: mkTarget([]), nativeEvent: {} })
  tMouse.onRowDoubleClick({ nativeEvent: {} })
  assert.deepEqual(tMouse.calls, { sel: [42, 42], connect: [42] })

  // Busy host guard still blocks touch connect.
  const tBusy = runHostRow({ coarse: true, busyHost: 42 })
  tBusy.onPointerDown({ pointerType: 'touch' })
  tBusy.onRowClick({ target: mkTarget([]), nativeEvent: {} })
  assert.deepEqual(tBusy.calls, { sel: [42], connect: [] })

  // Touch tap on trailing menu button / portalled menu item does not connect.
  const tMenu = runHostRow({ coarse: true })
  tMenu.onPointerDown({ pointerType: 'touch' })
  const menuEv = { target: mkTarget(['.desk-col-menu', 'button']), stopped: false, nativeEvent: {} }
  tMenu.onMenuCellClick(menuEv)
  if (!menuEv.stopped) tMenu.onRowClick(menuEv)
  assert.deepEqual(tMenu.calls, { sel: [], connect: [] })
  tMenu.onRowClick({ target: mkTarget(['[role="menuitem"]']), nativeEvent: {} })
  assert.deepEqual(tMenu.calls.connect, [])
}

// 8. Verify touch rowHint translations exist in both zh-CN and en.
const i18nSrc = readSrc('../src/i18n.ts')
assert.equal((i18nSrc.match(/'hosts\.rowHintTouch':/g) || []).length, 2, 'hosts.rowHintTouch in zh and en')
assert.equal((i18nSrc.match(/'rec\.rowHintTouch':/g) || []).length, 2, 'rec.rowHintTouch in zh and en')

console.log('desk-row-touch: all tests passed')
