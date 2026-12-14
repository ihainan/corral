// Unit tests for herdr/tmux icons, unified session option labels, ListboxSelect
// keyboard/typeahead/popover geometry logic, and agentOrder session mux propagation.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function transpileDataUrl(code) {
  const { outputText } = ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// 1. Load sessionName.ts with a minimal i18n stub (switchable between zh-CN and en)
let lang = 'en'
const DICT = {
  en: {
    'newAgent.sessionDefault': 'default session',
    'newAgent.sessionNumbered': 'session {n}',
    'tabs.shell': 'Shell',
    'tabs.shellN': 'Shell {n}',
    'picker.shell': 'Plain shell',
    'picker.herdrDefault': 'default',
  },
  'zh-CN': {
    'newAgent.sessionDefault': '默认会话',
    'newAgent.sessionNumbered': '会话 {n}',
    'tabs.shell': '终端',
    'tabs.shellN': '终端 {n}',
    'picker.shell': '普通终端',
    'picker.herdrDefault': '默认',
  },
}
globalThis.__muxTestT = (k, p) => {
  let s = DICT[lang][k] ?? k
  if (p) for (const [pk, pv] of Object.entries(p)) s = s.replace(`{${pk}}`, String(pv))
  return s
}

const sessionNameUrl = transpileDataUrl(
  readSrc('../src/terminal/sessionName.ts').replace(
    /^import \{ t \} from '\.\.\/i18n'\r?\n/m,
    'const t = (...a) => globalThis.__muxTestT(...a);\n',
  ),
)
const sessionName = await import(sessionNameUrl)

// 2. Load muxIcons.tsx against the same sessionName module
globalThis.React = {
  createElement: (type, props, ...children) => {
    const flat = children.flat(Infinity).filter((c) => c !== null && c !== undefined && c !== false && c !== true)
    if (typeof type === 'function') return type({ ...(props ?? {}), children: flat })
    return { type, props: props ?? {}, children: flat }
  },
  Fragment: ({ children }) => ({ type: 'Fragment', props: {}, children }),
}
const muxIconsUrl = transpileDataUrl(
  readSrc('../src/terminal/muxIcons.tsx').replace(
    /^import \{ sessionOptionParts[^}]*\} from '\.\/sessionName'\r?\n/m,
    `import { sessionOptionParts } from ${JSON.stringify(sessionNameUrl)};\n`,
  ),
)
const muxIcons = await import(muxIconsUrl)

// 3. Load listboxSelectLogic.ts
const listboxLogic = await import(transpileDataUrl(readSrc('../src/components/listboxSelectLogic.ts')))

// 4. Load agentOrder.ts (strip type-only imports)
const agentOrder = await import(transpileDataUrl(readSrc('../src/terminal/agentOrder.ts')))

function textOf(node) {
  if (node == null || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (typeof node === 'object') return textOf(node.props?.children) + textOf(node.children)
  return ''
}

function findAll(node, pred, out = []) {
  if (!node || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const c of node) findAll(c, pred, out)
    return out
  }
  if (pred(node)) out.push(node)
  findAll(node.children, pred, out)
  return out
}

// --- A. sessionName helpers ---
{
  lang = 'en'
  assert.equal(sessionName.sessionMuxKind({ persistence: 'herdr' }), 'herdr')
  assert.equal(sessionName.sessionMuxKind({ persistence: 'tmux' }), 'tmux')
  assert.equal(sessionName.sessionMuxKind({ persistence: 'none' }), undefined)
  assert.equal(sessionName.sessionMuxKind(null), undefined)

  // Named display_name MUST retain herdr / tmux type!
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: '101', persistence: 'herdr', mux_session: 'default', display_name: 'ZGCAI Services' }),
    '101 · ZGCAI Services · herdr',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: '101', persistence: 'tmux', mux_session: 'work', display_name: 'GPU Training' }),
    '101 · GPU Training · tmux',
  )
  // Default, numbered, and named raw sessions
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'Home Services', persistence: 'herdr', mux_session: '' }),
    'Home Services · default session · herdr',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: '101', persistence: 'herdr', mux_session: '3' }),
    '101 · session 3 · herdr',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: '101', persistence: 'herdr', mux_session: 'corral-ihainan-3' }),
    '101 · corral-ihainan-3 · herdr',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'gpu-node', persistence: 'tmux', mux_session: 'work' }),
    'gpu-node · work · tmux',
  )
  // hostOnly mode for single-tmux static display
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'gpu-node', persistence: 'tmux', mux_session: 'work' }, { hostOnly: true }),
    'gpu-node · tmux',
  )
  // OpenPicker running choice label keeps mux type even with display_name
  assert.equal(
    sessionName.runningChoiceLabel({ kind: 'herdr', name: 'default', display_name: 'ZGCAI Services' }),
    'ZGCAI Services · herdr',
  )
  assert.equal(
    sessionName.runningChoiceLabel({ kind: 'tmux', name: 'work' }),
    'work · tmux',
  )
  assert.equal(
    sessionName.runningChoiceLabel({ kind: 'shell', name: '' }),
    'Plain shell',
  )

  // Chinese localization
  lang = 'zh-CN'
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'Home Services', persistence: 'herdr', mux_session: 'default' }),
    'Home Services · 默认会话 · herdr',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: '101', persistence: 'herdr', mux_session: '3' }),
    '101 · 会话 3 · herdr',
  )
  assert.equal(
    sessionName.runningChoiceLabel({ kind: 'herdr', name: 'default' }),
    '默认 · herdr',
  )
}

// --- B. MuxIcon, MuxBadge, SessionOptionRow ---
{
  lang = 'en'
  const herdrSvg = muxIcons.MuxIcon({ kind: 'herdr' })
  const tmuxSvg = muxIcons.MuxIcon({ kind: 'tmux' })
  assert.equal(herdrSvg.type, 'svg')
  assert.equal(tmuxSvg.type, 'svg')
  assert.equal(herdrSvg.props.width, 16)
  assert.equal(herdrSvg.props.height, 16)
  assert.equal(herdrSvg.props.stroke, 'currentColor')
  assert.equal(tmuxSvg.props.stroke, 'currentColor')
  assert.equal(herdrSvg.props['aria-hidden'], 'true')
  assert.equal(tmuxSvg.props['aria-hidden'], 'true')
  // Visually distinct geometry
  assert.notEqual(JSON.stringify(herdrSvg.children), JSON.stringify(tmuxSvg.children), 'herdr and tmux SVGs must be visually distinct')

  const badge = muxIcons.MuxBadge({ kind: 'tmux' })
  assert.equal(textOf(badge), 'tmux')
  assert.equal(findAll(badge, (n) => n.type === 'svg').length, 1, 'MuxBadge includes icon alongside text')

  // SessionOptionRow always renders icon + host + session name + mux text even with display_name
  const rowNamed = muxIcons.SessionOptionRow({
    session: { host_name: '101', persistence: 'herdr', mux_session: 'default', display_name: 'ZGCAI Services' },
  })
  assert.equal(findAll(rowNamed, (n) => n.type === 'svg').length, 1)
  const txtNamed = textOf(rowNamed)
  assert.ok(txtNamed.includes('101'), 'includes host')
  assert.ok(txtNamed.includes('ZGCAI Services'), 'includes display_name')
  assert.ok(txtNamed.includes('herdr'), 'retains herdr text alongside display_name')

  const rowHostOnly = muxIcons.SessionOptionRow({
    session: { host_name: 'gpu-node', persistence: 'tmux', mux_session: 'work' },
    hostOnly: true,
  })
  const txtHostOnly = textOf(rowHostOnly)
  assert.ok(txtHostOnly.includes('gpu-node'))
  assert.ok(txtHostOnly.includes('tmux'))
  assert.ok(!txtHostOnly.includes('work'), 'hostOnly omits remote session name')
}

// --- C. ListboxSelect navigation, typeahead & viewport clamping ---
{
  const opts = [
    { text: 'Home Services · default session · herdr' },
    { text: '101 · ZGCAI Services · herdr' },
    { text: '101 · disabled session · tmux', disabled: true },
    { text: '101 · corral-ihainan-3 · herdr' },
    { text: 'gpu-node · work · tmux' },
  ]
  assert.equal(listboxLogic.findFirstEnabledIndex(opts), 0)
  assert.equal(listboxLogic.findLastEnabledIndex(opts), 4)
  // ArrowDown skips disabled index 2
  assert.equal(listboxLogic.findNextEnabledIndex(opts, 1, 1), 3)
  // ArrowUp skips disabled index 2 and wraps from 0 to 4
  assert.equal(listboxLogic.findNextEnabledIndex(opts, 3, -1), 1)
  assert.equal(listboxLogic.findNextEnabledIndex(opts, 0, -1), 4)
  assert.equal(listboxLogic.findNextEnabledIndex(opts, 4, 1), 0)

  // First-letter jump & cycling & multi-char prefix
  assert.equal(listboxLogic.findTypeaheadMatch(opts, 0, 'g', false), 4)
  assert.equal(listboxLogic.findTypeaheadMatch(opts, 0, '1', false), 1)
  // Repeating '1' cycles from index 1 -> skips disabled 2 -> lands on 3
  assert.equal(listboxLogic.findTypeaheadMatch(opts, 1, '1', true), 3)
  // Multi-char prefix "ho" stays on index 0
  assert.equal(listboxLogic.findTypeaheadMatch(opts, 0, 'ho', false), 0)
  // No match returns -1
  assert.equal(listboxLogic.findTypeaheadMatch(opts, 0, 'z', false), -1)

  // Popover placement: fits below normally
  const below = listboxLogic.computePopoverPosition(
    { top: 100, bottom: 138, left: 20, right: 320, width: 300 },
    180,
    { top: 0, left: 0, width: 1440, height: 900 },
  )
  assert.equal(below.placement, 'below')
  assert.ok(below.top >= 138 && below.top + below.maxHeight <= 900)
  assert.ok(below.left >= 8 && below.left + below.width <= 1440 - 8)

  // Popover placement: flips above when near bottom edge / soft keyboard
  const above = listboxLogic.computePopoverPosition(
    { top: 380, bottom: 418, left: 20, right: 320, width: 300 },
    200,
    { top: 0, left: 0, width: 390, height: 460 },
  )
  assert.equal(above.placement, 'above')
  assert.ok(above.top >= 8, `top=${above.top} must stay inside viewport`)
  assert.ok(above.top + Math.min(200, above.maxHeight) <= 380, 'sits cleanly above anchor')

  // Popover placement: clamps horizontally inside narrow viewport
  const clampedX = listboxLogic.computePopoverPosition(
    { top: 80, bottom: 118, left: 250, right: 550, width: 300 },
    120,
    { top: 0, left: 0, width: 390, height: 844 },
  )
  assert.ok(clampedX.left >= 8)
  assert.ok(clampedX.left + clampedX.width <= 390 - 8)
}

// --- D. agentOrder session grouping propagates mux kind ---
{
  const rows = [
    { key: 'a', title: 'Claude', where: '', status: 'idle', since: 200, current: false, mux: 'herdr', sessionGroup: '101 · ZGCAI Services · herdr' },
    { key: 'b', title: 'Codex', where: '', status: 'idle', since: 100, current: false, mux: 'tmux', sessionGroup: 'gpu-node · work · tmux' },
  ]
  const groups = agentOrder.buildAgentGroups(rows, { group: 'session', sort: 'recent' })
  const herdrGroup = groups.find((g) => g.label === '101 · ZGCAI Services · herdr')
  const tmuxGroup = groups.find((g) => g.label === 'gpu-node · work · tmux')
  assert.equal(herdrGroup?.kind, 'session')
  assert.equal(herdrGroup?.mux, 'herdr')
  assert.equal(tmuxGroup?.kind, 'session')
  assert.equal(tmuxGroup?.mux, 'tmux')
}

// --- E. Source wiring across all session selectors/lists ---
{
  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
  assert.match(newAgentSrc, /<ListboxSelect[\s\S]*?id="new-agent-session-select"/, 'NewAgentDialog uses ListboxSelect for session picker')
  assert.ok(
    ![...newAgentSrc.matchAll(/<select[\s\S]*?<\/select>/g)].some((m) => m[0].includes('sessionOptionLabel')),
    'NewAgentDialog does not use native <select> for sessions',
  )
  assert.match(newAgentSrc, /SessionOptionRow/, 'NewAgentDialog uses unified SessionOptionRow')

  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convoSrc, /hasMixedMux/, 'Conversation sidebar checks mixed mux types before showing herdr badges')
  assert.match(convoSrc, /MuxBadge/, 'Conversation sidebar uses MuxBadge with icon + text')
  assert.match(convoSrc, /g\.mux \? \(\s*<MuxIcon/, 'Conversation session group header renders MuxIcon')

  const openPickerSrc = readSrc('../src/pages/OpenPicker.tsx')
  assert.match(openPickerSrc, /runningChoiceLabel/, 'OpenPicker running sessions use runningChoiceLabel')
  assert.match(openPickerSrc, /<MuxIcon kind="herdr"/, 'OpenPicker herdr sessions use MuxIcon')
  assert.match(openPickerSrc, /<MuxIcon kind="tmux"/, 'OpenPicker tmux sessions use MuxIcon')

  const broadcastSrc = readSrc('../src/terminal/BroadcastDialog.tsx')
  assert.match(broadcastSrc, /MuxBadge/, 'BroadcastDialog shows MuxBadge for tmux/mixed targets')
}

console.log('mux-icons & ListboxSelect: all tests passed')
