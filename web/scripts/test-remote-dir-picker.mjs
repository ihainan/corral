import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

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
  .replace(
    /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
    'const ArrowUp = () => null, Check = () => null, ChevronRight = () => null, Copy = () => null, Eye = () => null, EyeOff = () => null, Folder = () => null, FolderOpen = () => null, FolderPlus = () => null, GitBranch = () => null, House = () => null, RotateCw = () => null, Search = () => null, TriangleAlert = () => null, X = () => null;\n',
  )
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__dpApi(...a), ApiError = globalThis.__dpApiError, errorText = (e) => e?.message || String(e);\n',
  )
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const Dialog = ({ children, dialogProps }) => React.createElement("div", { role: "dialog", ...(dialogProps || {}) }, children), MenuLayer = () => null, copyText = async () => true, useToast = () => () => {};\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const getLang = () => "zh-CN", hasKey = () => false, t = (k, p) => (p ? `${k}:${JSON.stringify(p)}` : k);\n')
  .replace(/^import \{[\s\S]*?\} from '\.\/remoteDirPickerLogic'\r?\n/m, 'const { buildBreadcrumbs, classifyDirError, cleanDirPath, extractVisibleDirs, joinDirPath, parentDirPath, planInitialDirPath, shouldFallbackToHome } = globalThis.__dpLogic;\n')

const compOut = ts.transpileModule(patchedComp, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
}).outputText

globalThis.__dpApi = async () => {
  throw new Error('unexpected api')
}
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

  const bodyEl = { tagName: 'BODY', label: 'BODY', inDialog: false, disabled: false, classList: { contains: () => false }, focus() { activeElement = bodyEl } }
  let activeElement = bodyEl
  let mounted = new Map() // identity key -> mock DOM element

  function makeEl(node) {
    const tag = typeof node.type === 'string' ? node.type.toUpperCase() : 'DIV'
    const cls = String(node.props?.className ?? '').split(/\s+/).filter(Boolean)
    const el = {
      tagName: tag,
      role: node.props?.role ?? '',
      label: textOf(node),
      inDialog: true,
      disabled: !!node.props?.disabled,
      classList: { contains: (c) => cls.includes(c) },
      scrollTo() {},
      scrollIntoView() {},
      focus() {
        if (!el.disabled) activeElement = el
      },
      select() {},
    }
    return el
  }

  function commitRefs(tree) {
    const nextMounted = new Map()
    let pathIdx = 0
    const walk = (node, trail) => {
      if (!node || typeof node !== 'object') return
      if (Array.isArray(node)) {
        node.forEach((child, i) => walk(child, `${trail}[${i}]`))
        return
      }
      const key = node.props?.key != null ? `${trail}#k:${node.props.key}` : `${trail}#${pathIdx++}:${String(node.type)}`
      if (node.props?.ref) {
        let el = mounted.get(key)
        if (!el || el.tagName !== (typeof node.type === 'string' ? node.type.toUpperCase() : 'DIV')) {
          el = makeEl(node)
        } else {
          const cls = String(node.props?.className ?? '').split(/\s+/).filter(Boolean)
          el.role = node.props?.role ?? ''
          el.label = textOf(node)
          el.disabled = !!node.props?.disabled
          el.classList = { contains: (c) => cls.includes(c) }
        }
        nextMounted.set(key, el)
        if (typeof node.props.ref === 'function') {
          node.props.ref(el)
        } else if (typeof node.props.ref === 'object') {
          node.props.ref.current = el
        }
      }
      walk(node.props?.children, key)
      walk(node.children, key)
    }
    walk(tree, 'root')
    // Simulate browser focus loss when the focused element is unmounted or disabled.
    const stillAlive = [...nextMounted.values()].includes(activeElement)
    if (activeElement !== bodyEl && (!stillAlive || activeElement.disabled)) {
      activeElement = bodyEl
    }
    mounted = nextMounted
  }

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
    get activeElement() {
      return activeElement
    },
    setActiveElement(el) {
      activeElement = el ?? bodyEl
    },
    dispatchKey(tree, key) {
      // Only events whose target is inside the dialog reach dialogProps.onKeyDown.
      if (!activeElement.inDialog) return false
      let prevented = false
      tree.props.dialogProps.onKeyDown({
        key,
        target: activeElement,
        preventDefault() {
          prevented = true
        },
      })
      return prevented || true
    },
    render(Component, props) {
      cursor = 0
      const tree = Component(props)
      commitRefs(tree)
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

// Scenario D: Keyboard focus is preserved inside the dialog after directory transitions
// (entering a subfolder, entering an empty subfolder, Backspace back up, and error states).
{
  const h = createHarness()
  const props = {
    sessionId: 's1',
    initialPath: '',
    listDir,
    onSelect: () => {},
    onClose: () => {},
  }
  const getRows = (t) => findAll(t, (n) => n.type === 'button' && n.props?.role === 'option')

  h.render(RemoteDirPickerDialog, props)
  await flush()
  let tree = h.render(RemoteDirPickerDialog, props)

  // Initial listing loaded (/home/alice): focus moves to first row ('projects').
  assert.equal(h.activeElement.tagName, 'BUTTON', 'expected focus on first folder button after initial load')
  assert.equal(h.activeElement.label, 'projects')

  // ArrowDown moves focus to 'secret', ArrowUp moves back to 'projects'.
  assert.ok(h.dispatchKey(tree, 'ArrowDown'))
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(h.activeElement.label, 'secret')
  assert.ok(h.dispatchKey(tree, 'ArrowUp'))
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(h.activeElement.label, 'projects')

  // Enter focused 'projects' folder -> 'projects' button unmounts; focus must NOT drop to BODY,
  // and must move to the new first folder ('corral').
  getRows(tree)[0].props.onClick()
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.notEqual(h.activeElement.tagName, 'BODY', 'focus must not fall to BODY after entering subfolder')
  assert.equal(h.activeElement.tagName, 'BUTTON')
  assert.equal(h.activeElement.label, 'corral')

  // Keyboard ArrowDown still reaches dialog handler because focus stayed inside the dialog.
  assert.ok(h.dispatchKey(tree, 'ArrowDown'))
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(h.activeElement.label, 'corral')

  // Enter 'corral' (empty visible dir — only hidden .git): focus must move to the list container
  // (or an enabled control inside the dialog), NOT BODY, so Backspace continues working.
  getRows(tree)[0].props.onClick()
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(getRows(tree).length, 0)
  assert.notEqual(h.activeElement.tagName, 'BODY', 'focus must not fall to BODY in empty subfolder')
  assert.equal(h.activeElement.role, 'listbox')

  // Press Backspace from empty dir -> returns to /home/alice/projects and focuses 'corral'.
  assert.ok(h.dispatchKey(tree, 'Backspace'))
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(textOf(tree).includes('/home/alice/projects'))
  assert.equal(h.activeElement.tagName, 'BUTTON')
  assert.equal(h.activeElement.label, 'corral')

  // Press Backspace again -> returns to /home/alice and focuses 'projects'.
  assert.ok(h.dispatchKey(tree, 'Backspace'))
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(h.activeElement.label, 'projects')

  // Navigate to 'secret' (permission_denied error) -> focus stays inside dialog (list container)
  // so Backspace still recovers to /home/alice.
  assert.ok(h.dispatchKey(tree, 'ArrowDown'))
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(h.activeElement.label, 'secret')
  getRows(tree)[1].props.onClick()
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(textOf(tree).includes('newAgent.dirPicker.errPermission'))
  assert.notEqual(h.activeElement.tagName, 'BODY', 'focus must not fall to BODY on directory error')
  assert.ok(h.dispatchKey(tree, 'Backspace'))
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(h.activeElement.label, 'projects')

  // Re-enter projects -> corral and click inline "show hidden" link button (which unmounts itself);
  // focus must move to the newly shown '.git' row instead of dropping to BODY.
  getRows(tree)[0].props.onClick()
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  getRows(tree)[0].props.onClick()
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  const inlineShowBtn = findAll(tree, (n) => n.type === 'button' && n.props?.className === 'link-btn')[0]
  assert.ok(inlineShowBtn)
  inlineShowBtn.props.onClick()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(h.activeElement.tagName, 'BUTTON')
  assert.equal(h.activeElement.label, '.git')
  assert.ok(h.dispatchKey(tree, 'Backspace'))
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(textOf(tree).includes('/home/alice/projects'))
  assert.equal(h.activeElement.tagName, 'BUTTON')
}

// Scenario E: 0-session cold host (hostId only) uses /api/hosts/{id}/files and handles
// interactive_auth_required / host_key_untrusted actionable error messages.
{
  const calls = []
  globalThis.__dpApi = async (method, url, body) => {
    calls.push({ method, url, body })
    if (method === 'GET' && url === '/api/hosts/42/files?path=') {
      return {
        path: '/home/dev',
        truncated: false,
        entries: [
          { name: 'alpha', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
          { name: 'workspace', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
        ],
      }
    }
    throw new FakeApiError('file_not_found', 'not found')
  }
  const h = createHarness()
  const props = {
    hostId: 42,
    initialPath: '',
    onSelect: () => {},
    onClose: () => {},
  }
  h.render(RemoteDirPickerDialog, props)
  await flush()
  const tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(calls.length, 1)
  assert.equal(calls[0].method, 'GET')
  assert.equal(calls[0].url, '/api/hosts/42/files?path=')
  const rows = findAll(tree, (n) => n.type === 'button' && n.props?.role === 'option')
  assert.deepEqual(rows.map((r) => textOf(r)), ['alpha', 'workspace'])

  // Actionable error on interactive_auth_required & host_key_untrusted
  for (const [code, needle] of [
    ['interactive_auth_required', '交互式认证'],
    ['host_key_untrusted', '指纹尚未信任'],
  ]) {
    globalThis.__dpApi = async () => {
      throw new FakeApiError(code, code)
    }
    const hErr = createHarness()
    hErr.render(RemoteDirPickerDialog, props)
    await flush()
    const tErr = hErr.render(RemoteDirPickerDialog, props)
    assert.ok(textOf(tErr).includes(needle), `expected actionable error containing "${needle}" for ${code}`)
  }
}

// Scenario F: Inline 新建文件夹 creation via cold host /api/hosts/{id}/files/mkdir,
// IME isComposing guard, 409 file_exists inline error recovery, and auto-entry on success.
{
  const coldFs = {
    '': {
      path: '/home/dev',
      truncated: false,
      entries: [
        { name: 'alpha', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
        { name: 'untitled-folder', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
      ],
    },
    '/home/dev': {
      path: '/home/dev',
      truncated: false,
      entries: [
        { name: 'alpha', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
        { name: 'untitled-folder', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
      ],
    },
  }
  const mkdirCalls = []
  globalThis.__dpApi = async (method, url, body) => {
    if (method === 'GET' && url.startsWith('/api/hosts/42/files?path=')) {
      const p = decodeURIComponent(url.slice('/api/hosts/42/files?path='.length))
      if (!coldFs[p]) throw new FakeApiError('file_not_found', 'not found')
      return coldFs[p]
    }
    if (method === 'POST' && url === '/api/hosts/42/files/mkdir') {
      mkdirCalls.push(body)
      if (body.name === 'alpha') {
        throw new FakeApiError('file_exists', 'exists')
      }
      const created = `${body.dir}/${body.name}`
      coldFs[created] = { path: created, truncated: false, entries: [] }
      return { path: created }
    }
    throw new Error(`unexpected api: ${method} ${url}`)
  }
  const h = createHarness()
  const props = {
    hostId: 42,
    initialPath: '',
    onSelect: () => {},
    onClose: () => {},
  }
  h.render(RemoteDirPickerDialog, props)
  await flush()
  let tree = h.render(RemoteDirPickerDialog, props)

  // Click '+ 新建文件夹' -> opens inline editor pre-filled with 'untitled-folder-2' (since 'untitled-folder' exists)
  const newBtn = findAll(tree, (n) => n.type === 'button' && String(n.props?.className ?? '').includes('dir-picker-mkdir-btn'))[0]
  assert.ok(newBtn, 'expected new folder button in toolbar')
  newBtn.props.onClick()
  tree = h.render(RemoteDirPickerDialog, props)
  let mkInput = findAll(tree, (n) => n.type === 'input' && n.props?.className === 'dir-picker-mkdir-input')[0]
  assert.ok(mkInput, 'expected inline mkdir input')
  assert.equal(mkInput.props.value, 'untitled-folder-2')

  // IME composing Enter must NOT submit
  mkInput.props.onKeyDown({
    key: 'Enter',
    nativeEvent: { isComposing: true },
    preventDefault() {},
    stopPropagation() {},
  })
  await flush()
  assert.equal(mkdirCalls.length, 0, 'isComposing Enter must be ignored')

  // Type existing name 'alpha' and press Enter -> 409 error keeps input mounted & preserves typed name
  mkInput.props.onChange({ target: { value: 'alpha' } })
  tree = h.render(RemoteDirPickerDialog, props)
  mkInput = findAll(tree, (n) => n.type === 'input' && n.props?.className === 'dir-picker-mkdir-input')[0]
  mkInput.props.onKeyDown({
    key: 'Enter',
    nativeEvent: { isComposing: false },
    preventDefault() {},
    stopPropagation() {},
  })
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  mkInput = findAll(tree, (n) => n.type === 'input' && n.props?.className === 'dir-picker-mkdir-input')[0]
  assert.ok(mkInput, '409 error must keep inline mkdir input mounted')
  assert.equal(mkInput.props.value, 'alpha', '409 error must preserve typed name')
  const errEl = findAll(tree, (n) => n.props?.className === 'dir-picker-mkdir-err' && n.props?.role === 'alert')[0]
  assert.ok(errEl && textOf(errEl).includes('已存在'), 'expected inline 409 conflict error text')

  // Fix name to 'new-repo' and press Enter -> creates folder and enters /home/dev/new-repo
  mkInput.props.onChange({ target: { value: 'new-repo' } })
  tree = h.render(RemoteDirPickerDialog, props)
  mkInput = findAll(tree, (n) => n.type === 'input' && n.props?.className === 'dir-picker-mkdir-input')[0]
  mkInput.props.onKeyDown({
    key: 'Enter',
    nativeEvent: { isComposing: false },
    preventDefault() {},
    stopPropagation() {},
  })
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(mkdirCalls.length, 2)
  assert.deepEqual(mkdirCalls[1], { dir: '/home/dev', name: 'new-repo' })
  assert.ok(textOf(tree).includes('/home/dev/new-repo'), 'should navigate into newly created folder')
}

// Scenario G: Dual-mode filter + path jump + Backspace highlights exited folder (not index 0).
{
  const navFs = {
    '': {
      path: '/home/dev',
      truncated: false,
      entries: [
        { name: 'alpha', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
        { name: 'projects', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
        { name: 'zeta', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
      ],
    },
    '/home/dev': {
      path: '/home/dev',
      truncated: false,
      entries: [
        { name: 'alpha', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
        { name: 'projects', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
        { name: 'zeta', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' },
      ],
    },
    '/home/dev/projects': {
      path: '/home/dev/projects',
      truncated: false,
      entries: [{ name: 'corral', type: 'dir', link: false, size: 0, mtime: 1, mode: 'drwxr-xr-x' }],
    },
    '/home/dev/projects/corral': {
      path: '/home/dev/projects/corral',
      truncated: false,
      entries: [],
    },
  }
  const h = createHarness()
  const props = {
    sessionId: 's1',
    initialPath: '',
    listDir: async (p) => {
      if (!navFs[p]) throw new FakeApiError('file_not_found', 'not found')
      return navFs[p]
    },
    onSelect: () => {},
    onClose: () => {},
  }
  const getRows = (t) => findAll(t, (n) => n.type === 'button' && n.props?.role === 'option')

  h.render(RemoteDirPickerDialog, props)
  await flush()
  let tree = h.render(RemoteDirPickerDialog, props)
  assert.deepEqual(getRows(tree).map((r) => textOf(r)), ['alpha', 'projects', 'zeta'])

  // Plain text filters visible folders without showing Go button
  let searchInput = findAll(tree, (n) => n.type === 'input' && n.props?.className === 'dir-picker-search-input')[0]
  assert.ok(searchInput)
  searchInput.props.onChange({ target: { value: 'proj' } })
  tree = h.render(RemoteDirPickerDialog, props)
  assert.deepEqual(getRows(tree).map((r) => textOf(r)), ['projects'])
  assert.equal(findAll(tree, (n) => n.type === 'button' && String(n.props?.className ?? '').includes('dir-picker-go-btn')).length, 0)

  // Path input starting with '/' shows Go button and jumps on Enter
  searchInput = findAll(tree, (n) => n.type === 'input' && n.props?.className === 'dir-picker-search-input')[0]
  searchInput.props.onChange({ target: { value: '/home/dev/projects/corral' } })
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(findAll(tree, (n) => n.type === 'button' && String(n.props?.className ?? '').includes('dir-picker-go-btn')).length, 1)
  searchInput = findAll(tree, (n) => n.type === 'input' && n.props?.className === 'dir-picker-search-input')[0]
  searchInput.props.onKeyDown({ key: 'Enter', nativeEvent: { isComposing: false }, preventDefault() {} })
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(textOf(tree).includes('/home/dev/projects/corral'))

  // Backspace returns to /home/dev/projects -> focuses 'corral'
  assert.ok(h.dispatchKey(tree, 'Backspace'))
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(h.activeElement.label, 'corral')

  // Backspace again returns to /home/dev -> specifically highlights exited folder 'projects' (index 1, NOT 'alpha'!)
  assert.ok(h.dispatchKey(tree, 'Backspace'))
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(h.activeElement.label, 'projects', 'Backspace must highlight the folder just exited')
}

// ============================================================================
// Scenario H: P1-1 preferHostApi uses /api/hosts/{id}/files* even when stale sessionId is passed,
//             and P2-11 stale mkdir completion does NOT navigate after user moves away!
// ============================================================================
{
  const apiUrls = []
  let resolveSlowMkdir
  globalThis.__dpApi = (method, url) => {
    apiUrls.push(`${method} ${url}`)
    if (method === 'GET' && url === '/api/hosts/77/files?path=') {
      return Promise.resolve({
        path: '/home/dev',
        entries: [{ name: 'repo-a', type: 'dir' }, { name: 'repo-b', type: 'dir' }],
      })
    }
    if (method === 'GET' && url === '/api/hosts/77/files?path=%2Fhome%2Fdev%2Frepo-a') {
      return Promise.resolve({ path: '/home/dev/repo-a', entries: [] })
    }
    if (method === 'POST' && url === '/api/hosts/77/files/mkdir') {
      return new Promise((resolve) => {
        resolveSlowMkdir = () => resolve({ ok: true })
      })
    }
    throw new Error(`unexpected api call (must prefer host API, not stale session): ${method} ${url}`)
  }
  const h = createHarness()
  const props = {
    sessionId: 'stale-sess-on-old-host',
    hostId: 77,
    preferHostApi: true,
    initialPath: '',
    onSelect: () => {},
    onClose: () => {},
  }
  h.render(RemoteDirPickerDialog, props)
  await flush()
  let tree = h.render(RemoteDirPickerDialog, props)
  assert.equal(apiUrls[0], 'GET /api/hosts/77/files?path=', 'preferHostApi must call /api/hosts/{id}/files')

  // Start mkdir in /home/dev and submit (stays pending)
  const newBtn = findAll(tree, (n) => n.type === 'button' && String(n.props?.className ?? '').includes('dir-picker-mkdir-btn'))[0]
  newBtn.props.onClick()
  tree = h.render(RemoteDirPickerDialog, props)
  let mkInput = findAll(tree, (n) => n.type === 'input' && n.props?.className === 'dir-picker-mkdir-input')[0]
  mkInput.props.onChange({ target: { value: 'slow-dir' } })
  tree = h.render(RemoteDirPickerDialog, props)
  mkInput = findAll(tree, (n) => n.type === 'input' && n.props?.className === 'dir-picker-mkdir-input')[0]
  mkInput.props.onKeyDown({ key: 'Enter', nativeEvent: { isComposing: false }, preventDefault() {}, stopPropagation() {} })
  await flush()
  assert.equal(apiUrls[1], 'POST /api/hosts/77/files/mkdir', 'preferHostApi mkdir must call /api/hosts/{id}/files/mkdir')

  // User navigates into /home/dev/repo-a BEFORE slow mkdir resolves
  const repoABtn = findAll(
    tree,
    (n) => n.type === 'button' && String(n.props?.className ?? '').includes('dir-picker-row') && textOf(n).includes('repo-a'),
  )[0]
  assert.ok(repoABtn)
  repoABtn.props.onClick()
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(textOf(tree).includes('/home/dev/repo-a'))

  // Now slow mkdir resolves -> must NOT hijack user back into /home/dev/slow-dir!
  resolveSlowMkdir()
  await flush()
  tree = h.render(RemoteDirPickerDialog, props)
  assert.ok(textOf(tree).includes('/home/dev/repo-a'), 'stale mkdir must not override subsequent navigation')
  assert.equal(apiUrls.some((u) => u.includes('slow-dir')), false, 'stale mkdir must not trigger load(createdPath)')
}

console.log('remote dir picker tests: ok')
