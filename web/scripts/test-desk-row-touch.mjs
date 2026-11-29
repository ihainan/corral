import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const wbFile = ts.createSourceFile('workbench.tsx', readSrc('../src/workbench.tsx'), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)

const fnNode = wbFile.statements.find(
  (s) => ts.isFunctionDeclaration(s) && s.name?.text === 'shouldActivateDeskRowOnClick',
)
assert.ok(fnNode, 'expected shouldActivateDeskRowOnClick in workbench.tsx')

const { outputText } = ts.transpileModule(fnNode.getText(wbFile), {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { shouldActivateDeskRowOnClick } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

const mkTarget = (matchedSelectors = []) => ({
  closest(sel) {
    const parts = sel.split(',').map((s) => s.trim())
    return matchedSelectors.some((m) => parts.includes(m)) ? {} : null
  },
})

// 1. Coarse pointer (touch): tapping a normal row cell activates it.
assert.equal(shouldActivateDeskRowOnClick(mkTarget([]), true), true)
assert.equal(shouldActivateDeskRowOnClick(null, true), true)

// 2. Fine pointer (mouse): single-clicking a normal row cell only selects, never activates.
assert.equal(shouldActivateDeskRowOnClick(mkTarget([]), false), false)

// 3. Coarse pointer: tapping menu cell, menu items, buttons, links, or form controls does NOT activate.
for (const hit of ['.desk-col-menu', '[role="menu"]', '[role="menuitem"]', 'button', 'a', 'input', 'select', 'textarea', 'label']) {
  assert.equal(
    shouldActivateDeskRowOnClick(mkTarget([hit]), true),
    false,
    `expected coarse tap on ${hit} not to activate row`,
  )
}

// 4. Verify Hosts.tsx and Recordings.tsx wire up coarse single-tap, menu click stopPropagation,
//    busyHost guard, non-duplicate double-click, and touch rowHint strings.
const hostsSrc = readSrc('../src/pages/Hosts.tsx')
assert.match(hostsSrc, /title=\{t\(coarse \? 'hosts\.rowHintTouch' : 'hosts\.rowHint'\)\}/)
assert.match(hostsSrc, /if \(shouldActivateDeskRowOnClick\(e\.target, coarse\) && busyHost !== h\.id\) void connect\(h\)/)
assert.match(hostsSrc, /onDoubleClick=\{\(\) => !coarse && busyHost !== h\.id && void connect\(h\)\}/)
assert.match(hostsSrc, /<td className="desk-col-menu" onClick=\{\(e\) => e\.stopPropagation\(\)\} onDoubleClick=\{\(e\) => e\.stopPropagation\(\)\}>/)

const recSrc = readSrc('../src/pages/Recordings.tsx')
assert.match(recSrc, /title=\{t\(coarse \? 'rec\.rowHintTouch' : 'rec\.rowHint'\)\}/)
assert.match(recSrc, /if \(shouldActivateDeskRowOnClick\(e\.target, coarse\)\) open\(r\)/)
assert.match(recSrc, /onDoubleClick=\{\(\) => !coarse && open\(r\)\}/)
assert.match(recSrc, /<td className="desk-col-menu" onClick=\{\(e\) => e\.stopPropagation\(\)\} onDoubleClick=\{\(e\) => e\.stopPropagation\(\)\}>/)

// 5. Simulate Hosts row click/double-click + menu stopPropagation end-to-end.
{
  const runHostRow = ({ coarse, busyHost = null }) => {
    const calls = { sel: [], connect: [] }
    const h = { id: 42 }
    const onRowClick = (e) => {
      calls.sel.push(h.id)
      if (shouldActivateDeskRowOnClick(e.target, coarse) && busyHost !== h.id) calls.connect.push(h.id)
    }
    const onRowDoubleClick = () => {
      if (!coarse && busyHost !== h.id) calls.connect.push(h.id)
    }
    const onMenuCellClick = (e) => {
      e.stopped = true
    }
    return { calls, onRowClick, onRowDoubleClick, onMenuCellClick }
  }

  // Touch tap on row connects immediately; subsequent dblclick does not double-connect.
  const t1 = runHostRow({ coarse: true })
  t1.onRowClick({ target: mkTarget([]) })
  t1.onRowDoubleClick()
  assert.deepEqual(t1.calls, { sel: [42], connect: [42] })

  // Touch tap while busyHost matches does not connect again.
  const tBusy = runHostRow({ coarse: true, busyHost: 42 })
  tBusy.onRowClick({ target: mkTarget([]) })
  assert.deepEqual(tBusy.calls, { sel: [42], connect: [] })

  // Touch tap on trailing menu button / portalled menu item does not connect.
  const tMenu = runHostRow({ coarse: true })
  const menuEv = { target: mkTarget(['.desk-col-menu', 'button']), stopped: false }
  tMenu.onMenuCellClick(menuEv)
  if (!menuEv.stopped) tMenu.onRowClick(menuEv)
  assert.deepEqual(tMenu.calls, { sel: [], connect: [] })
  tMenu.onRowClick({ target: mkTarget(['[role="menuitem"]']) })
  assert.deepEqual(tMenu.calls.connect, [])

  // Mouse single click only selects; double click connects.
  const m1 = runHostRow({ coarse: false })
  m1.onRowClick({ target: mkTarget([]) })
  assert.deepEqual(m1.calls, { sel: [42], connect: [] })
  m1.onRowDoubleClick()
  assert.deepEqual(m1.calls, { sel: [42], connect: [42] })
}

// 6. Verify touch rowHint translations exist in both zh-CN and en.
const i18nSrc = readSrc('../src/i18n.ts')
assert.equal((i18nSrc.match(/'hosts\.rowHintTouch':/g) || []).length, 2, 'hosts.rowHintTouch in zh and en')
assert.equal((i18nSrc.match(/'rec\.rowHintTouch':/g) || []).length, 2, 'rec.rowHintTouch in zh and en')

console.log('desk-row-touch: all tests passed')
