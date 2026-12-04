import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

// 1. Unit tests for pure helpers in remoteDirPickerLogic.ts.
const logicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/remoteDirPickerLogic.ts', import.meta.url)), 'utf8')
const logicOut = ts.transpileModule(logicSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const logic = await import(`data:text/javascript;base64,${Buffer.from(logicOut).toString('base64')}`)

assert.equal(logic.cleanDirPath('/home/alice/../bob//proj/'), '/home/bob/proj')
assert.equal(logic.cleanDirPath('/'), '/')
assert.equal(logic.parentDirPath('/home/alice/proj'), '/home/alice')
assert.equal(logic.parentDirPath('/home'), '/')
assert.equal(logic.parentDirPath('/'), '/')
assert.equal(logic.joinDirPath('/', 'home'), '/home')
assert.equal(logic.joinDirPath('/home/alice', 'proj'), '/home/alice/proj')

assert.deepEqual(logic.buildBreadcrumbs('/home/alice/proj'), [
  { label: '/', path: '/' },
  { label: 'home', path: '/home' },
  { label: 'alice', path: '/home/alice' },
  { label: 'proj', path: '/home/alice/proj' },
])
assert.deepEqual(logic.buildBreadcrumbs('/'), [{ label: '/', path: '/' }])

assert.deepEqual(logic.planInitialDirPath(''), { mode: 'home' })
assert.deepEqual(logic.planInitialDirPath('~'), { mode: 'home' })
assert.deepEqual(logic.planInitialDirPath('~/'), { mode: 'home' })
assert.deepEqual(logic.planInitialDirPath('~/work/corral/'), { mode: 'tilde', sub: 'work/corral' })
assert.deepEqual(logic.planInitialDirPath('/opt/app/'), { mode: 'abs', path: '/opt/app' })
assert.deepEqual(logic.planInitialDirPath('relative/dir'), { mode: 'home' })

const sampleListing = {
  path: '/home/alice/corral',
  truncated: false,
  entries: [
    { name: 'README.md', type: 'file', link: false, size: 100, mtime: 1, mode: '-rw-r--r--' },
    { name: 'web', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
    { name: '.git', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
    { name: '.github', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
    { name: 'cmd', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
    { name: 'internal', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
  ],
}
// Default hides dot-prefixed folders, excludes files, sorts by name, and still detects .git.
const hiddenOff = logic.extractVisibleDirs(sampleListing, false)
assert.deepEqual(
  hiddenOff.dirs.map((d) => d.name),
  ['cmd', 'internal', 'web'],
)
assert.equal(hiddenOff.hiddenDirCount, 2)
assert.equal(hiddenOff.isGitRepo, true)

// Toggling hidden shows dot-prefixed folders too.
const hiddenOn = logic.extractVisibleDirs(sampleListing, true)
assert.deepEqual(
  hiddenOn.dirs.map((d) => d.name),
  ['.git', '.github', 'cmd', 'internal', 'web'],
)
assert.equal(hiddenOn.isGitRepo, true)

assert.equal(logic.classifyDirError('permission_denied'), 'permission')
assert.equal(logic.classifyDirError('file_not_found'), 'not_found')
assert.equal(logic.classifyDirError('sftp_failed'), 'failed')
assert.equal(logic.shouldFallbackToHome('file_not_found'), true)
assert.equal(logic.shouldFallbackToHome('not_a_folder'), true)
assert.equal(logic.shouldFallbackToHome('permission_denied'), false)

// 2. Behavioral component tests for RemoteDirPickerDialog:
//    enter folder, go up (button + Backspace + breadcrumb), select & fill back,
//    hidden directory toggle, permission/failure/truncated messages.
class FakeApiError extends Error {
  constructor(code, message) {
    super(message || code)
    this.code = code
  }
}

const compSrc = readFileSync(fileURLToPath(new URL('../src/terminal/RemoteDirPickerDialog.tsx', import.meta.url)), 'utf8')
const patchedComp = compSrc
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const useCallback = (...a) => globalThis.__dpReact.useCallback(...a), useEffect = (...a) => globalThis.__dpReact.useEffect(...a), useMemo = (...a) => globalThis.__dpReact.useMemo(...a), useRef = (...a) => globalThis.__dpReact.useRef(...a), useState = (...a) => globalThis.__dpReact.useState(...a);\n',
  )
  .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const ArrowUp = () => null, ChevronRight = () => null, Eye = () => null, EyeOff = () => null, Folder = () => null, GitBranch = () => null, House = () => null, RotateCw = () => null, TriangleAlert = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/api'\r?\n/m, 'const api = async () => { throw new Error("unexpected api") }, ApiError = globalThis.__dpApiError, errorText = (e) => e?.message || String(e);\n')
  .replace(/^import \{ Dialog \} from '\.\.\/components\/ui'\r?\n/m, 'const Dialog = ({ children, dialogProps }) => React.createElement("div", { role: "dialog", ...(dialogProps || {}) }, children);\n')
  .replace(/^import \{ t \} from '\.\.\/i18n'\r?\n/m, 'const t = (k, p) => (p ? `${k}:${JSON.stringify(p)}` : k);\n')
  .replace(/^import \{[\s\S]*?\} from '\.\/remoteDirPickerLogic'\r?\n/m, 'const { buildBreadcrumbs, classifyDirError, extractVisibleDirs, joinDirPath, parentDirPath, planInitialDirPath, shouldFallbackToHome } = globalThis.__dpLogic;\n')

const compOut = ts.transpileModule(patchedComp, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
}).outputText

globalThis.__dpApiError = FakeApiError
globalThis.__dpLogic = logic
globalThis.React = {
  createElement: (type, props, ...children) => ({ type, props: props ?? {}, children: children.flat() }),
  Fragment: Symbol('Fragment'),
}

function createHarness() {
  const slots = []
  const pendingEffects = []
  let cursor = 0
  const sameDeps = (a, b) => a && b && a.length === b.length && a.every((v, i) => Object.is(v, b[i]))

  globalThis.__dpReact = {
    useState: (init) => {
      const i = cursor++
      if (!slots[i]) slots[i] = { value: typeof init === 'function' ? init() : init }
      const set = (next) => {
        slots[i].value = typeof next === 'function' ? next(slots[i].value) : next
      }
      return [slots[i].value, set]
    },
    useRef: (init) => {
      const i = cursor++
      if (!slots[i]) slots[i] = { value: { current: init } }
      return slots[i].value
    },
    useMemo: (fn, deps) => {
      const i = cursor++
      if (!slots[i] || !sameDeps(slots[i].deps, deps)) {
        slots[i] = { deps, value: fn() }
      }
      return slots[i].value
    },
    useCallback: (fn, deps) => {
      const i = cursor++
      if (!slots[i] || !sameDeps(slots[i].deps, deps)) {
        slots[i] = { deps, value: fn }
      }
      return slots[i].value
    },
    useEffect: (fn, deps) => {
      const i = cursor++
      if (!slots[i] || !sameDeps(slots[i].deps, deps)) {
        slots[i] = { deps }
        pendingEffects.push(fn)
      }
    },
  }

  return {
    render(Component, props) {
      cursor = 0
      const tree = Component(props)
      while (pendingEffects.length > 0) {
        const fn = pendingEffects.shift()
        fn()
      }
      return tree
    },
  }
}

const { RemoteDirPickerDialog } = await import(`data:text/javascript;base64,${Buffer.from(compOut).toString('base64')}`)

const findAll = (node, pred, out = []) => {
  if (!node || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const x of node) findAll(x, pred, out)
    return out
  }
  if (pred(node)) out.push(node)
  findAll(node.props?.children, pred, out)
  findAll(node.children, pred, out)
  return out
}
const textOf = (node) => {
  if (node == null || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  return textOf(node.props?.children) + textOf(node.children)
}
const flush = () => new Promise((r) => setTimeout(r, 0))

const fsTree = {
  '': {
    path: '/home/alice',
    truncated: false,
    entries: [
      { name: 'notes.txt', type: 'file', link: false, size: 12, mtime: 1, mode: '-rw-r--r--' },
      { name: 'projects', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
      { name: '.config', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
      { name: 'secret', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwx------' },
    ],
  },
  '/home/alice': {
    path: '/home/alice',
    truncated: false,
    entries: [
      { name: 'notes.txt', type: 'file', link: false, size: 12, mtime: 1, mode: '-rw-r--r--' },
      { name: 'projects', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
      { name: '.config', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
      { name: 'secret', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwx------' },
    ],
  },
  '/home/alice/projects': {
    path: '/home/alice/projects',
    truncated: true,
    entries: [
      { name: '.git', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
      { name: 'corral', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
    ],
  },
  '/home/alice/projects/corral': {
    path: '/home/alice/projects/corral',
    truncated: false,
    entries: [{ name: '.git', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' }],
  },
}

const listDir = async (p) => {
  if (p === '/home/alice/secret') throw new FakeApiError('permission_denied', 'permission denied')
  if (p === '/does/not/exist') throw new FakeApiError('file_not_found', 'not found')
  if (p === '/broken') throw new FakeApiError('sftp_failed', 'sftp dropped')
  const hit = fsTree[p]
  if (!hit) throw new FakeApiError('file_not_found', 'not found')
  return hit
}

// Scenario A: Missing initial path falls back to home, default hides dot-dirs,
// toggling hidden shows .config, entering projects shows git badge & truncated notice,
// Backspace goes up, clicking Select fills path back and closes.
{
  const h = createHarness()
  let selected = null
  let closed = 0
  const props = {
    sessionId: 's1',
    initialPath: '/does/not/exist',
    listDir,
    onSelect: (p) => (selected = p),
    onClose: () => closed++,
  }

  h.render(RemoteDirPickerDialog, props)
  await flush()
  let tree = h.render(RemoteDirPickerDialog, props)

  const getRows = (t) => findAll(t, (n) => n.type === 'button' && n.props?.role === 'option')

  // Should fall back to /home/alice, showing only non-hidden folders ('projects', 'secret').
  let rows = getRows(tree)
  assert.deepEqual(rows.map((r) => textOf(r)), ['projects', 'secret'])

  // Toggle hidden directories -> '.config' now appears first.
  const toggleBtn = findAll(tree, (n) => n.type === 'button' && textOf(n).includes('newAgent.dirPicker.showHidden'))[0]
  assert.ok(toggleBtn, 'expected showHidden toggle button')
  toggleBtn.props.onClick()
  tree = h.render(RemoteDirPickerDialog, props)
  rows = getRows(tree)
  assert.deepEqual(rows.map((r) => textOf(r)), ['.config', 'projects', 'secret'])

  // Turn hidden back off and enter 'projects'.
  findAll(tree, (n) => n.type === 'button' && textOf(n).includes('newAgent.dirPicker.showHidden'))[0].props.onClick()
  tree = h.render(RemoteDirPickerDialog, props)
  rows = getRows(tree)
  rows[0].props.onClick() // enter 'projects'
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)

  // Now in /home/alice/projects: git badge + truncated warning + child 'corral'.
  assert.ok(textOf(tree).includes('newAgent.dirPicker.gitRepo'), 'expected git repo badge')
  assert.ok(textOf(tree).includes('newAgent.dirPicker.truncated'), 'expected truncated notice')
  rows = getRows(tree)
  assert.deepEqual(rows.map((r) => textOf(r)), ['corral'])

  // Enter 'corral' via keyboard Enter on container, then select it!
  tree.props.dialogProps.onKeyDown({ key: 'Enter', target: { tagName: 'DIV', classList: { contains: () => false } }, preventDefault() {} })
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(textOf(tree).includes('/home/alice/projects/corral'))

  // Press Backspace -> returns to parent /home/alice/projects.
  tree.props.dialogProps.onKeyDown({ key: 'Backspace', target: { tagName: 'DIV' }, preventDefault() {} })
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(textOf(tree).includes('/home/alice/projects'))

  // Click '选择此目录' -> fills '/home/alice/projects' and closes.
  const selectBtn = findAll(tree, (n) => n.type === 'button' && textOf(n).includes('newAgent.dirPicker.select'))[0]
  assert.ok(selectBtn && !selectBtn.props.disabled)
  selectBtn.props.onClick()
  assert.equal(selected, '/home/alice/projects')
  assert.equal(closed, 1)
}

// Scenario B: Permission denied & read failure messages + recovery via '上一级'.
{
  const h = createHarness()
  const props = {
    sessionId: 's1',
    initialPath: '~/',
    listDir,
    onSelect: () => {},
    onClose: () => {},
  }
  h.render(RemoteDirPickerDialog, props)
  await flush()
  let tree = h.render(RemoteDirPickerDialog, props)

  // Click into 'secret' -> permission_denied error banner.
  const secretRow = findAll(tree, (n) => n.type === 'button' && n.props?.role === 'option' && textOf(n) === 'secret')[0]
  assert.ok(secretRow)
  secretRow.props.onClick()
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(textOf(tree).includes('newAgent.dirPicker.errPermission'), 'expected permission denied prompt')

  // Recovery via '上一级' button in error actions returns to /home/alice.
  const upBtns = findAll(tree, (n) => n.type === 'button' && textOf(n).includes('newAgent.dirPicker.up'))
  upBtns[upBtns.length - 1].props.onClick()
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(!textOf(tree).includes('newAgent.dirPicker.errPermission'))
  assert.deepEqual(
    findAll(tree, (n) => n.type === 'button' && n.props?.role === 'option').map((r) => textOf(r)),
    ['projects', 'secret'],
  )
}

// Scenario C: Generic SFTP failure shows explicit error message.
{
  const h = createHarness()
  const props = {
    sessionId: 's1',
    initialPath: '/broken',
    listDir,
    onSelect: () => {},
    onClose: () => {},
  }
  h.render(RemoteDirPickerDialog, props)
  await flush()
  const tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(textOf(tree).includes('newAgent.dirPicker.errFailed'), 'expected read failure prompt')
}

console.log('remote dir picker tests: ok')
