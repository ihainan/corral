// Unit tests for herdr/tmux icons, unified session option labels, canonical
// session grouping keys, ListboxSelect keyboard/typeahead/active-value/popover
// geometry logic, and agentOrder session mux propagation.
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

function accessibleTextOf(node) {
  if (node == null || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(accessibleTextOf).join('')
  if (typeof node === 'object') {
    if (node.props?.['aria-hidden'] === 'true' || node.props?.['aria-hidden'] === true) return ''
    return accessibleTextOf(node.props?.children) + accessibleTextOf(node.children)
  }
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

// --- A. sessionName helpers & Finding 11 (tmux real remote name, never herdr default translation) ---
{
  lang = 'en'
  assert.equal(sessionName.sessionMuxKind({ persistence: 'herdr' }), 'herdr')
  assert.equal(sessionName.sessionMuxKind({ persistence: 'tmux' }), 'tmux')
  assert.equal(sessionName.sessionMuxKind({ persistence: 'none' }), undefined)
  assert.equal(sessionName.sessionMuxKind(null), undefined)

  // Named display_name MUST retain herdr / tmux type
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: '101', persistence: 'herdr', mux_session: 'default', display_name: 'ZGCAI Services' }),
    '101 · ZGCAI Services · herdr',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: '101', persistence: 'tmux', mux_session: 'work', display_name: 'GPU Training' }),
    '101 · GPU Training · tmux',
  )
  // Default, numbered, and named raw herdr sessions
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
  // tmux ALWAYS preserves its real remote name ("work", "default", "0")
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'gpu-node', persistence: 'tmux', mux_session: 'work' }),
    'gpu-node · work · tmux',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'gpu-node', persistence: 'tmux', mux_session: 'default' }),
    'gpu-node · default · tmux',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'gpu-node', persistence: 'tmux', mux_session: '0' }),
    'gpu-node · 0 · tmux',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'gpu-node', persistence: 'tmux', mux_session: '' }),
    'gpu-node · tmux',
  )
  // hostOnly mode for single-tmux static display
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'gpu-node', persistence: 'tmux', mux_session: 'work' }, { hostOnly: true }),
    'gpu-node · tmux',
  )
  // OpenPicker running choice name & label
  assert.equal(
    sessionName.runningChoiceName({ kind: 'herdr', name: 'default', display_name: 'ZGCAI Services' }),
    'ZGCAI Services',
  )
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

  // Chinese localization: herdr default translates to 默认/默认会话, tmux "default" / "0" MUST NOT be rewritten!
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
    sessionName.runningChoiceName({ kind: 'herdr', name: 'default' }),
    '默认',
  )
  assert.equal(
    sessionName.runningChoiceLabel({ kind: 'herdr', name: 'default' }),
    '默认 · herdr',
  )
  assert.equal(
    sessionName.runningChoiceName({ kind: 'tmux', name: 'default' }),
    'default',
    'tmux session literally named "default" must keep remote name in zh-CN',
  )
  assert.equal(
    sessionName.runningChoiceLabel({ kind: 'tmux', name: 'default' }),
    'default · tmux',
    'tmux runningChoiceLabel must not translate "default" as herdr default in zh-CN',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: '101', persistence: 'tmux', mux_session: 'default' }),
    '101 · default · tmux',
    'tmux sessionOptionLabel must keep "default" verbatim in zh-CN',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: '101', persistence: 'tmux', mux_session: '0' }),
    '101 · 0 · tmux',
    'tmux numeric session name "0" must stay verbatim in zh-CN',
  )
}

// --- B. MuxIcon, MuxBadge, SessionOptionRow & Finding 9 (accessible separators) ---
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
  assert.notEqual(JSON.stringify(herdrSvg.children), JSON.stringify(tmuxSvg.children), 'herdr and tmux SVGs must be visually distinct')

  const badge = muxIcons.MuxBadge({ kind: 'tmux' })
  assert.equal(textOf(badge), 'tmux')
  assert.equal(findAll(badge, (n) => n.type === 'svg').length, 1, 'MuxBadge includes icon alongside text')

  // SessionOptionRow renders icon + host + session name + mux text AND accessible separators (Finding 9)
  const rowTmux = muxIcons.SessionOptionRow({
    session: { host_name: 'workstation', persistence: 'tmux', mux_session: 'alpha' },
  })
  assert.equal(findAll(rowTmux, (n) => n.type === 'svg').length, 1)
  const axText = accessibleTextOf(rowTmux)
  assert.equal(axText, 'workstation, alpha, tmux', 'accessible name must separate host, session, and mux type')
  assert.ok(!axText.includes('workstationalpha'), 'host and session name must never concatenate in AX tree')

  const rowNamed = muxIcons.SessionOptionRow({
    session: { host_name: '101', persistence: 'herdr', mux_session: 'default', display_name: 'ZGCAI Services' },
  })
  assert.equal(accessibleTextOf(rowNamed), '101, ZGCAI Services, herdr')

  const rowHostOnly = muxIcons.SessionOptionRow({
    session: { host_name: 'gpu-node', persistence: 'tmux', mux_session: 'work' },
    hostOnly: true,
  })
  assert.equal(accessibleTextOf(rowHostOnly), 'gpu-node, tmux')
  assert.ok(!textOf(rowHostOnly).includes('work'), 'hostOnly omits remote session name')
}

// --- C. ListboxSelect navigation, Finding 1 (value-bound highlight), Finding 2 (500ms prefix typeahead), viewport clamping ---
{
  const opts = [
    { value: 's-home', text: 'Home Services · default session · herdr' },
    { value: 's-zgcai', text: '101 · ZGCAI Services · herdr' },
    { value: 's-off', text: '101 · disabled session · tmux', disabled: true },
    { value: 's-corral', text: '101 · corral-ihainan-3 · herdr' },
    { value: 's-gpu', text: 'gpu-node · work · tmux' },
  ]
  assert.equal(listboxLogic.findFirstEnabledIndex(opts), 0)
  assert.equal(listboxLogic.findLastEnabledIndex(opts), 4)
  assert.equal(listboxLogic.findNextEnabledIndex(opts, 1, 1), 3)
  assert.equal(listboxLogic.findNextEnabledIndex(opts, 3, -1), 1)
  assert.equal(listboxLogic.findNextEnabledIndex(opts, 0, -1), 4)
  assert.equal(listboxLogic.findNextEnabledIndex(opts, 4, 1), 0)

  // Finding 1: Active highlight stays bound to option value across list refresh
  const abc = [
    { value: 'A', text: 'alpha' },
    { value: 'B', text: 'beta' },
    { value: 'C', text: 'charlie' },
  ]
  // Highlight B, then A disappears -> B shifts to index 0, highlight stays on B (NOT C!)
  const bc = [abc[1], abc[2]]
  assert.equal(listboxLogic.resolveActiveValue(bc, 'B'), 'B', 'removing earlier option keeps highlight on B')
  // Highlight B, then B itself disappears -> highlight clears to null (NOT silently shifted to C!)
  const ac = [abc[0], abc[2]]
  assert.equal(listboxLogic.resolveActiveValue(ac, 'B'), null, 'removing highlighted option clears highlight instead of targeting C')

  // Finding 2: Closed/open typeahead accumulates 500ms prefix without switching twice on "al"
  const prefixOpts = [
    { value: 'beta', text: 'beta · herdr' },
    { value: 'alpha', text: 'alpha · herdr' },
    { value: 'alpine', text: 'alpine · herdr' },
  ]
  let st = { buffer: '', lastAt: 0 }
  let selected = 0 // beta
  const onChanges = []
  const press = (ch, now) => {
    const res = listboxLogic.stepTypeahead(prefixOpts, selected, ch, st, now)
    st = res.nextState
    if (res.nextIndex >= 0 && res.nextIndex !== selected) {
      selected = res.nextIndex
      onChanges.push(prefixOpts[selected].value)
    }
  }
  press('a', 1000)
  press('l', 1150) // within 500ms -> buffer "al" -> stays on alpha, ZERO second onChange!
  assert.equal(prefixOpts[selected].value, 'alpha', 'typing "al" must stay on alpha')
  assert.deepEqual(onChanges, ['alpha'], 'typing "al" must only trigger onChange once')
  press('p', 1280) // buffer "alp" -> still matches alpha (ZERO extra onChange!)
  assert.equal(prefixOpts[selected].value, 'alpha')
  assert.deepEqual(onChanges, ['alpha'])
  press('i', 1380) // buffer "alpi" -> advances to alpine
  assert.equal(prefixOpts[selected].value, 'alpine', 'typing "alpi" advances to alpine')
  assert.deepEqual(onChanges, ['alpha', 'alpine'])
  // After > 500ms window expires, pressing 'a' cycles back to alpha
  press('a', 2000)
  assert.equal(prefixOpts[selected].value, 'alpha')
  // Repeating same single char 'a' within 500ms cycles to alpine
  press('a', 2100)
  assert.equal(prefixOpts[selected].value, 'alpine')

  // Popover placement
  const below = listboxLogic.computePopoverPosition(
    { top: 100, bottom: 138, left: 20, right: 320, width: 300 },
    180,
    { top: 0, left: 0, width: 1440, height: 900 },
  )
  assert.equal(below.placement, 'below')
  assert.ok(below.top >= 138 && below.top + below.maxHeight <= 900)
  assert.ok(below.left >= 8 && below.left + below.width <= 1440 - 8)

  const above = listboxLogic.computePopoverPosition(
    { top: 380, bottom: 418, left: 20, right: 320, width: 300 },
    200,
    { top: 0, left: 0, width: 390, height: 460 },
  )
  assert.equal(above.placement, 'above')
  assert.ok(above.top >= 8)
  assert.ok(above.top + Math.min(200, above.maxHeight) <= 380)

  const clampedX = listboxLogic.computePopoverPosition(
    { top: 80, bottom: 118, left: 250, right: 550, width: 300 },
    120,
    { top: 0, left: 0, width: 390, height: 844 },
  )
  assert.ok(clampedX.left >= 8)
  assert.ok(clampedX.left + clampedX.width <= 390 - 8)
}

// --- D. Finding 4: Canonical sessionGroupKey prevents merging distinct sessions with identical display text ---
{
  lang = 'en'
  const sNumeric = { id: 's-1', host_id: 7, host_name: 'dev', persistence: 'herdr', mux_session: '1' }
  const sAliased = { id: 's-2', host_id: 7, host_name: 'dev', persistence: 'herdr', mux_session: 'default', display_name: 'session 1' }
  // Both format to the exact same display text:
  assert.equal(sessionName.sessionOptionLabel(sNumeric), 'dev · session 1 · herdr')
  assert.equal(sessionName.sessionOptionLabel(sAliased), 'dev · session 1 · herdr')
  // Yet their canonical group keys MUST differ:
  const k1 = sessionName.sessionGroupKey(sNumeric)
  const k2 = sessionName.sessionGroupKey(sAliased)
  assert.notEqual(k1, k2, 'distinct herdr sessions must produce distinct sessionGroupKey')

  const rows = [
    { key: 'a', title: 'Claude 1', where: '', status: 'idle', since: 200, current: false, mux: 'herdr', sessionGroup: sessionName.sessionOptionLabel(sNumeric), sessionGroupKey: k1 },
    { key: 'b', title: 'Claude 2', where: '', status: 'idle', since: 150, current: false, mux: 'herdr', sessionGroup: sessionName.sessionOptionLabel(sAliased), sessionGroupKey: k2 },
    { key: 'c', title: 'Codex', where: '', status: 'idle', since: 100, current: false, mux: 'tmux', sessionGroup: 'gpu-node · work · tmux', sessionGroupKey: '9|tmux||name:work' },
  ]
  const groups = agentOrder.buildAgentGroups(rows, { group: 'session', sort: 'recent' })
  const sessionGroups = groups.filter((g) => g.kind === 'session')
  assert.equal(sessionGroups.length, 3, 'two distinct herdr sessions with identical display label must NOT merge')
  assert.notEqual(sessionGroups[0].id, sessionGroups[1].id, 'group IDs must use canonical sessionGroupKey')
  assert.equal(sessionGroups[0].label, 'dev · session 1 · herdr')
  assert.equal(sessionGroups[1].label, 'dev · session 1 · herdr')
  const tmuxGroup = sessionGroups.find((g) => g.mux === 'tmux')
  assert.equal(tmuxGroup?.label, 'gpu-node · work · tmux')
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
  assert.match(newAgentSrc, /fallbackFocus=/, 'NewAgentDialog passes fallbackFocus to ListboxSelect (Finding 3)')

  const listboxSrc = readSrc('../src/components/ListboxSelect.tsx')
  assert.match(listboxSrc, /closest<HTMLElement>\('\[aria-modal="true"\]'\)/, 'ListboxSelect portals inside modal dialog (Finding 6)')
  assert.match(listboxSrc, /aria-haspopup=\{useSheetMode \? 'dialog' : 'listbox'\}/, 'ListboxSelect aligns aria-haspopup with popup kind (Finding 7)')
  assert.ok(!listboxSrc.includes('pinFocus='), 'ListboxSelect sheet does not pin focus away from Cancel button (Finding 7)')
  assert.match(listboxSrc, /e\.key === 'Home'[\s\S]*?e\.key === 'End'/, 'ListboxSelect handles Home/End when closed (Finding 8)')

  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convoSrc, /hasMixedMux/, 'Conversation sidebar checks mixed mux types before showing herdr badges')
  assert.match(convoSrc, /MuxBadge/, 'Conversation sidebar uses MuxBadge with icon + text')
  assert.match(convoSrc, /g\.mux \? \(\s*<MuxIcon/, 'Conversation session group header renders MuxIcon')

  const openPickerSrc = readSrc('../src/pages/OpenPicker.tsx')
  assert.match(openPickerSrc, /runningChoiceName/, 'OpenPicker running sessions separate name from non-shrinking mux pill (Finding 10)')
  assert.match(openPickerSrc, /pick-title-row is-nowrap/, 'OpenPicker running sessions keep mux pill unclipped (Finding 10)')
  assert.match(openPickerSrc, /<MuxIcon kind="herdr"/, 'OpenPicker herdr sessions use MuxIcon')
  assert.match(openPickerSrc, /<MuxIcon kind="tmux"/, 'OpenPicker tmux sessions use MuxIcon')

  const broadcastSrc = readSrc('../src/terminal/BroadcastDialog.tsx')
  assert.match(broadcastSrc, /MuxBadge/, 'BroadcastDialog shows MuxBadge for tmux/mixed targets')
}

console.log('mux-icons & ListboxSelect: all tests passed')
