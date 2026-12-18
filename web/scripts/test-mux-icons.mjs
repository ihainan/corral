// Unit tests for herdr/tmux icons, unified session option labels, canonical
// session grouping keys, ListboxSelect keyboard/typeahead/active-value/popover
// geometry logic, and agentOrder session mux propagation.
import assert from 'node:assert/strict'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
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
    'newAgent.sessionDefault': 'Default session',
    'newAgent.sessionNumbered': 'Session {n}',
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
    sessionName.sessionOptionLabel({ host_name: 'host-a', persistence: 'herdr', mux_session: 'default', display_name: 'Demo Services' }),
    'host-a · Demo Services · herdr',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'host-a', persistence: 'tmux', mux_session: 'work', display_name: 'GPU Training' }),
    'host-a · GPU Training · tmux',
  )
  // Default, numbered, and named raw herdr sessions
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'Home Services', persistence: 'herdr', mux_session: '' }),
    'Home Services · Default session · herdr',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'host-a', persistence: 'herdr', mux_session: '3' }),
    'host-a · Session 3 · herdr',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'host-a', persistence: 'herdr', mux_session: 'corral-dev-3' }),
    'host-a · corral-dev-3 · herdr',
  )
  // sessionWhich unifies all four session naming cases across Hosts / Tabs / dialogs
  const sDefaultHerdr = { id: 'h-def', host_id: 1, host_name: 'host-a', persistence: 'herdr', mux_session: 'default', created_at: 1 }
  const sNumHerdr = { id: 'h-num', host_id: 1, host_name: 'host-a', persistence: 'herdr', mux_session: '3', created_at: 2 }
  const sRawHerdr = { id: 'h-raw', host_id: 1, host_name: 'host-a', persistence: 'herdr', mux_session: 'corral-dev-3', created_at: 3 }
  const sNamedHerdr = { id: 'h-named', host_id: 1, host_name: 'host-a', persistence: 'herdr', mux_session: 'default', display_name: 'Demo Services', created_at: 4 }
  const sTmuxDefault = { id: 't-def', host_id: 1, host_name: 'host-a', persistence: 'tmux', mux_session: 'default', created_at: 5 }
  const sTmuxZero = { id: 't-0', host_id: 1, host_name: 'host-a', persistence: 'tmux', mux_session: '0', created_at: 6 }
  const allMix = [sDefaultHerdr, sNumHerdr, sRawHerdr, sNamedHerdr, sTmuxDefault, sTmuxZero]
  assert.equal(sessionName.sessionWhich(sDefaultHerdr, allMix), 'Default session')
  assert.equal(sessionName.sessionWhich(sNumHerdr, allMix), 'Session 3')
  assert.equal(sessionName.sessionWhich(sRawHerdr, allMix), 'corral-dev-3')
  assert.equal(sessionName.sessionWhich(sNamedHerdr, allMix), 'Demo Services')
  assert.equal(sessionName.sessionWhich(sTmuxDefault, allMix), 'default')
  assert.equal(sessionName.sessionWhich(sTmuxZero, allMix), '0')
  assert.equal(sessionName.legacySessionWhich(sDefaultHerdr, allMix), 'herdr')
  assert.equal(sessionName.legacySessionWhich(sRawHerdr, allMix), 'herdr corral-dev-3')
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
    sessionName.runningChoiceName({ kind: 'herdr', name: 'default', display_name: 'Demo Services' }),
    'Demo Services',
  )
  assert.equal(
    sessionName.runningChoiceLabel({ kind: 'herdr', name: 'default', display_name: 'Demo Services' }),
    'Demo Services · herdr',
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
    sessionName.sessionOptionLabel({ host_name: 'host-a', persistence: 'herdr', mux_session: '3' }),
    'host-a · 会话 3 · herdr',
  )
  assert.equal(
    sessionName.runningChoiceName({ kind: 'herdr', name: 'default' }),
    '默认会话',
  )
  assert.equal(
    sessionName.runningChoiceLabel({ kind: 'herdr', name: 'default' }),
    '默认会话 · herdr',
  )
  assert.equal(
    sessionName.runningChoiceName({ kind: 'herdr', name: '3' }),
    '会话 3',
  )
  assert.equal(
    sessionName.sessionWhich(sDefaultHerdr, allMix),
    '默认会话',
  )
  assert.equal(
    sessionName.sessionWhich(sNumHerdr, allMix),
    '会话 3',
  )
  assert.equal(
    sessionName.sessionWhich(sRawHerdr, allMix),
    'corral-dev-3',
  )
  assert.equal(
    sessionName.sessionWhich(sNamedHerdr, allMix),
    'Demo Services',
  )
  assert.equal(
    sessionName.sessionWhich(sTmuxDefault, allMix),
    'default',
  )
  assert.equal(
    sessionName.sessionWhich(sTmuxZero, allMix),
    '0',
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
    sessionName.sessionOptionLabel({ host_name: 'host-a', persistence: 'tmux', mux_session: 'default' }),
    'host-a · default · tmux',
    'tmux sessionOptionLabel must keep "default" verbatim in zh-CN',
  )
  assert.equal(
    sessionName.sessionOptionLabel({ host_name: 'host-a', persistence: 'tmux', mux_session: '0' }),
    'host-a · 0 · tmux',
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
  // herdr is the upstream ram mark, filled; tmux is a stroked line drawing. Both follow currentColor.
  assert.equal(herdrSvg.props.fill, 'currentColor')
  assert.equal(herdrSvg.props.viewBox, '100 124 388 388')
  assert.equal(tmuxSvg.props.stroke, 'currentColor')
  assert.equal(herdrSvg.props['aria-hidden'], 'true')
  assert.equal(tmuxSvg.props['aria-hidden'], 'true')
  assert.notEqual(JSON.stringify(herdrSvg.children), JSON.stringify(tmuxSvg.children), 'herdr and tmux SVGs must be visually distinct')

  const badge = muxIcons.MuxBadge({ kind: 'tmux' })
  assert.equal(textOf(badge), 'tmux')
  assert.equal(findAll(badge, (n) => n.type === 'svg').length, 1, 'MuxBadge includes icon alongside text')

  // SessionOptionRow renders host + session name + single trailing MuxBadge (icon + text) with accessible separators
  const rowTmux = muxIcons.SessionOptionRow({
    session: { host_name: 'workstation', persistence: 'tmux', mux_session: 'alpha' },
  })
  assert.equal(findAll(rowTmux, (n) => n.type === 'svg').length, 1, 'SessionOptionRow must render exactly one mux SVG (inside trailing MuxBadge, never duplicated)')
  assert.equal(findAll(rowTmux, (n) => n.props?.className === 'session-opt-kind').length, 1, 'SessionOptionRow renders trailing MuxBadge')
  assert.equal(findAll(rowTmux, (n) => n.props?.className?.includes('session-opt-ic')).length, 0, 'SessionOptionRow must not duplicate a leading mux icon')
  const axText = accessibleTextOf(rowTmux)
  assert.equal(axText, 'workstation, alpha, tmux', 'accessible name must separate host, session, and mux type')
  assert.ok(!axText.includes('workstationalpha'), 'host and session name must never concatenate in AX tree')

  const rowNamed = muxIcons.SessionOptionRow({
    session: { host_name: 'host-a', persistence: 'herdr', mux_session: 'default', display_name: 'Demo Services' },
  })
  assert.equal(accessibleTextOf(rowNamed), 'host-a, Demo Services, herdr')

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
    { value: 's-demo', text: 'host-a · Demo Services · herdr' },
    { value: 's-off', text: 'host-a · disabled session · tmux', disabled: true },
    { value: 's-corral', text: 'host-a · corral-dev-3 · herdr' },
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
  const sAliased = { id: 's-2', host_id: 7, host_name: 'dev', persistence: 'herdr', mux_session: 'default', display_name: 'Session 1' }
  // Both format to the exact same display text:
  assert.equal(sessionName.sessionOptionLabel(sNumeric), 'dev · Session 1 · herdr')
  assert.equal(sessionName.sessionOptionLabel(sAliased), 'dev · Session 1 · herdr')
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
  assert.equal(sessionGroups[0].label, 'dev · Session 1 · herdr')
  assert.equal(sessionGroups[1].label, 'dev · Session 1 · herdr')
  const tmuxGroup = sessionGroups.find((g) => g.mux === 'tmux')
  assert.equal(tmuxGroup?.label, 'gpu-node · work · tmux')
}

// --- D2. Round 3 Item 4: tmux sessionGroupKey distinguishes tmux_socket before meta arrives ---
{
  const sockFirst = {
    id: 't-1',
    host_id: 7,
    host_name: 'dev',
    persistence: 'tmux',
    mux_session: 'alpha',
    tmux_session_id: '$1',
    tmux_socket: 'first',
  }
  const sockSecond = {
    id: 't-2',
    host_id: 7,
    host_name: 'dev',
    persistence: 'tmux',
    mux_session: 'bravo',
    tmux_session_id: '$1',
    tmux_socket: 'second',
  }
  const sockDefault = {
    id: 't-3',
    host_id: 7,
    host_name: 'dev',
    persistence: 'tmux',
    mux_session: 'charlie',
    tmux_session_id: '$1',
    tmux_socket: '',
  }
  const kFirst = sessionName.sessionGroupKey(sockFirst)
  const kSecond = sessionName.sessionGroupKey(sockSecond)
  const kDefault = sessionName.sessionGroupKey(sockDefault)
  assert.equal(kFirst, '7|tmux|first|$1', 'tmux_socket included in sessionGroupKey before meta arrives')
  assert.equal(kSecond, '7|tmux|second|$1', 'distinct tmux_socket produces distinct sessionGroupKey')
  assert.equal(kDefault, '7|tmux||$1', 'empty default tmux_socket stays distinct from named sockets')
  assert.notEqual(kFirst, kSecond)
  assert.notEqual(kFirst, kDefault)
  assert.equal(
    sessionName.sessionGroupKey({
      ...sockFirst,
      meta: { t: 'tmux', server_pid: 1234, socket_path: '/tmp/first', session_id: '$1' },
    }),
    '7|tmux|/tmp/first#1234|$1',
    'meta.socket_path + server_pid takes precedence when summary is present',
  )

  const rows = [sockFirst, sockSecond, sockDefault].map((s, idx) => ({
    key: s.id,
    title: s.mux_session,
    where: '',
    status: 'idle',
    since: 300 - idx * 50,
    current: false,
    mux: 'tmux',
    sessionGroup: sessionName.sessionOptionLabel(s),
    sessionGroupKey: sessionName.sessionGroupKey(s),
  }))
  const groups = agentOrder.buildAgentGroups(rows, { group: 'session', sort: 'recent' }).filter((g) => g.kind === 'session')
  assert.equal(groups.length, 3, 'tmux sessions on different sockets with identical $1 must NOT merge into one group')
}

// --- D3. Round 3 Item 3: Legacy saved session-group collapsed IDs migrate cleanly ---
{
  lang = 'en'
  const sHerdr = { id: 's-h', host_id: 7, host_name: 'dev', persistence: 'herdr', mux_session: 'default' }
  const sTmux = { id: 's-t', host_id: 7, host_name: 'dev', persistence: 'tmux', mux_session: 'work', tmux_session_id: '$2', tmux_socket: 'custom' }
  const rows = [
    {
      key: 'a',
      title: 'Claude',
      where: '',
      status: 'idle',
      since: 200,
      current: false,
      mux: 'herdr',
      sessionGroup: sessionName.sessionOptionLabel(sHerdr),
      sessionGroupKey: sessionName.sessionGroupKey(sHerdr),
      sessionGroupLegacy: `${sHerdr.host_name} · ${sessionName.legacySessionWhich(sHerdr, [sHerdr, sTmux])}`,
    },
    {
      key: 'b',
      title: 'Codex',
      where: '',
      status: 'idle',
      since: 150,
      current: false,
      mux: 'tmux',
      sessionGroup: sessionName.sessionOptionLabel(sTmux),
      sessionGroupKey: sessionName.sessionGroupKey(sTmux),
      sessionGroupLegacy: `${sTmux.host_name} · ${sessionName.legacySessionWhich(sTmux, [sHerdr, sTmux])}`,
    },
  ]
  const groups = agentOrder.buildAgentGroups(rows, { group: 'session', sort: 'recent' })
  const herdrGroup = groups.find((g) => g.id === 'sess:7|herdr|')
  const tmuxGroup = groups.find((g) => g.id === 'sess:7|tmux|custom|$2')
  assert.ok(herdrGroup?.legacyIds?.includes('sess:dev · herdr'), 'pre-muxicon herdr legacy ID registered')
  assert.ok(herdrGroup?.legacyIds?.includes('sess:dev · Default session · herdr'), 'current display-text legacy ID registered')
  assert.ok(herdrGroup?.legacyIds?.includes('sess:dev · default session · herdr'), 'lowercase round-1 display-text legacy ID preserved')
  assert.ok(tmuxGroup?.legacyIds?.includes('sess:dev · work'), 'pre-muxicon tmux legacy ID registered')
  assert.ok(tmuxGroup?.legacyIds?.includes('sess:dev · work · tmux'), 'round-1 tmux display-text legacy ID registered')

  // Migrate both pre-muxicon and round-1 saved IDs while preserving offline/project IDs
  const m1 = agentOrder.migrateLegacyGroupIds(
    ['sess:dev · herdr', 'sess:dev · work · tmux', 'sess:offline-host · old', 'proj:/repo'],
    groups,
  )
  assert.equal(m1.changed, true)
  assert.deepEqual(m1.next, ['sess:7|herdr|', 'sess:7|tmux|custom|$2', 'sess:offline-host · old', 'proj:/repo'])

  // Idempotent once migrated
  const m2 = agentOrder.migrateLegacyGroupIds(m1.next, groups)
  assert.equal(m2.changed, false)
  assert.deepEqual(m2.next, m1.next)

  // Collision case: two distinct sessions sharing the same old display label both inherit collapsed state
  const collidingGroups = [
    { id: 'sess:7|herdr|1', legacyIds: ['sess:dev · session 1 · herdr'] },
    { id: 'sess:7|herdr|', legacyIds: ['sess:dev · session 1 · herdr'] },
  ]
  const mCol = agentOrder.migrateLegacyGroupIds(['sess:dev · session 1 · herdr', 'sess:7|herdr|1'], collidingGroups)
  assert.equal(mCol.changed, true)
  assert.deepEqual(mCol.next, ['sess:7|herdr|1', 'sess:7|herdr|'])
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
  assert.match(newAgentSrc, /sessionFieldHadFocusRef/, 'NewAgentDialog only recovers focus when session picker held focus (Round 3 Item 2)')
  assert.ok(!newAgentSrc.includes('!formRef.current?.contains(document.activeElement)'), 'NewAgentDialog does not steal focus from sibling modal dialogs (Round 3 Item 2)')

  const listboxSrc = readSrc('../src/components/ListboxSelect.tsx')
  assert.match(listboxSrc, /closest<HTMLElement>\('\[aria-modal="true"\]'\)/, 'ListboxSelect portals inside modal dialog (Finding 6)')
  assert.match(listboxSrc, /insertBefore\(slot, portalTarget\.firstChild\)/, 'ListboxSelect mounts modal portal slot before form to preserve sticky dialog footer (Round 3 Item 1)')
  assert.match(listboxSrc, /const effectiveSheet = open \? sheet : useSheetMode/, 'ListboxSelect locks aria-haspopup to open popup kind across resize (Round 3 Item 5)')
  assert.match(listboxSrc, /aria-haspopup=\{effectiveSheet \? 'dialog' : 'listbox'\}/, 'ListboxSelect aligns aria-haspopup with active popup kind (Round 3 Item 5)')
  assert.ok(!listboxSrc.includes('aria-owns'), 'ListboxSelect omits redundant aria-owns that duplicates combobox AX value (Round 3 Item 5)')
  assert.ok(!listboxSrc.includes('pinFocus='), 'ListboxSelect sheet does not pin focus away from Cancel button (Finding 7)')
  assert.match(listboxSrc, /e\.key === 'Home'[\s\S]*?e\.key === 'End'/, 'ListboxSelect handles Home/End when closed (Finding 8)')

  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  // Conversation.tsx may render <MuxBadge only twice: session group header and hover card (never agent rows).
  const convoMuxBadges = [...convoSrc.matchAll(/<MuxBadge\b/g)]
  assert.equal(convoMuxBadges.length, 2, `Conversation.tsx must render <MuxBadge> exactly twice (session group header and hover card), got ${convoMuxBadges.length}`)
  assert.match(convoSrc, /\{tipRow\.mux && <MuxBadge/, 'The row\'s hover card still says herdr or tmux')
  assert.match(convoSrc, /<MuxBadge kind=\{g\.mux\} size=\{12\} className="convo-list-gmux" \/>/, 'Conversation session group header uses single trailing MuxBadge')
  assert.ok(!convoSrc.includes('<MuxIcon'), 'Conversation must not duplicate a leading MuxIcon alongside trailing badges')
  assert.match(convoSrc, /migrateLegacyGroupIds/, 'Conversation migrates legacy persisted session-group fold IDs (Round 3 Item 3)')

  // Static whitelist defense: only approved session/header/card/admin files may import MuxBadge or MuxIcon.
  const srcRoot = fileURLToPath(new URL('../src', import.meta.url))
  const ALLOWED_MUX_IMPORTERS = new Set([
    'terminal/muxIcons.tsx',
    'terminal/Conversation.tsx',
    'pages/AgentsChat.tsx',
    'pages/Terminal.tsx',
    'pages/TerminalTabs.tsx',
    'pages/Hosts.tsx',
    'pages/OpenPicker.tsx',
    'terminal/newAgent.tsx',
    'pages/Admin.tsx',
    'pages/AdminPhase2.tsx',
  ])
  const walkTs = (dir, out = []) => {
    for (const name of readdirSync(dir)) {
      const full = join(dir, name)
      const st = statSync(full)
      if (st.isDirectory()) walkTs(full, out)
      else if (/\.(?:ts|tsx)$/.test(name)) out.push(full)
    }
    return out
  }
  const actualImporters = []
  for (const file of walkTs(srcRoot)) {
    const rel = relative(srcRoot, file).replace(/\\/g, '/')
    const text = readFileSync(file, 'utf8')
    const usesMux =
      /\b(?:MuxBadge|MuxIcon)\b/.test(text) ||
      /from\s+['"][^'"]*muxIcons['"]/.test(text)
    if (usesMux) {
      actualImporters.push(rel)
      assert.ok(
        ALLOWED_MUX_IMPORTERS.has(rel),
        `Unexpected MuxBadge/MuxIcon usage in ${rel}; add only approved session/header/card components to whitelist`,
      )
    }
  }
  assert.ok(!actualImporters.includes('palette.tsx'), 'palette.tsx must not import MuxBadge or MuxIcon')
  assert.ok(!actualImporters.includes('terminal/BroadcastDialog.tsx'), 'BroadcastDialog.tsx must not import MuxBadge or MuxIcon')
  assert.ok(actualImporters.length > 0, 'whitelist scan must find approved mux badge consumers')

  // History target menu ("Import into") must not repeat herdr/tmux in both label text and MuxBadge.
  const histMenuStart = newAgentSrc.indexOf('const buildHistoryTargetMenuItems')
  const histMenuBlock = newAgentSrc.slice(histMenuStart, histMenuStart + 700)
  assert.ok(!histMenuBlock.includes('sessionOptionLabel('), 'History target menu must use sessionOptionParts instead of duplicating mux in sessionOptionLabel')
  assert.match(histMenuBlock, /sessionOptionParts\(s\)/, 'History target menu extracts host/name via sessionOptionParts')
  assert.match(histMenuBlock, /trail:\s*\(/, 'History target menu places MuxBadge in trailing slot')

  const openPickerSrc = readSrc('../src/pages/OpenPicker.tsx')
  assert.match(openPickerSrc, /runningChoiceName/, 'OpenPicker running sessions separate name from non-shrinking mux pill (Finding 10)')
  assert.match(openPickerSrc, /pick-title-row is-nowrap/, 'OpenPicker running sessions keep mux pill unclipped (Finding 10)')
  assert.match(openPickerSrc, /<MuxBadge kind=\{muxKind\} size=\{12\} className="session-opt-kind" \/>/, 'OpenPicker running sessions use single trailing MuxBadge')
  assert.match(openPickerSrc, /<MuxIcon kind="herdr"/, 'OpenPicker herdr sessions use MuxIcon')
  assert.match(openPickerSrc, /<MuxIcon kind="tmux"/, 'OpenPicker tmux sessions use MuxIcon')

  // Round 2: status bars & terminal chrome use single trailing MuxBadge (never leading MuxIcon + trailing pill)
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.ok(!agentsChatSrc.includes('<MuxIcon'), 'AgentsChat status bar must not render duplicate leading MuxIcon')
  assert.match(agentsChatSrc, /<MuxBadge kind=\{parts\.mux\} size=\{11\} className="wb-status-session-kind" \/>/, 'AgentsChat status bar uses single trailing MuxBadge')

  const terminalSrc = readSrc('../src/pages/Terminal.tsx')
  assert.ok(!terminalSrc.includes('<MuxIcon'), 'Terminal top bar, status bar, and switcher must not render duplicate leading MuxIcon')
  assert.match(terminalSrc, /<MuxBadge kind=\{parts\.mux\} size=\{12\} className="term-host-mux-kind" \/>/, 'Terminal top bar uses single trailing MuxBadge')
  assert.match(terminalSrc, /<MuxBadge kind=\{parts\.mux\} size=\{11\} className="wb-status-session-kind" \/>/, 'Terminal status bar uses single trailing MuxBadge')
  assert.match(terminalSrc, /<MuxBadge kind=\{mux\} size=\{12\} \/>/, 'Terminal switcher uses single trailing MuxBadge')

  const broadcastSrc = readSrc('../src/terminal/BroadcastDialog.tsx')
  assert.ok(!broadcastSrc.includes('MuxBadge'), 'BroadcastDialog rows leave the room to the name')
  assert.match(broadcastSrc, /item\.mux \?\? ''\)\.toLowerCase\(\)\.includes\(q\)/, 'BroadcastDialog still finds targets by herdr or tmux')

  // Hosts running rows: single trailing MuxBadge for both herdr & tmux, never inline leading herdr icon
  const hostsSrc = readSrc('../src/pages/Hosts.tsx')
  assert.ok(!hostsSrc.includes('hosts-row-mux-ic'), 'Hosts running rows must not render inline leading herdr icon before title')
  assert.match(hostsSrc, /\{mux && <MuxBadge kind=\{mux\} size=\{12\} \/>\}/, 'Hosts running rows always render trailing MuxBadge for both herdr and tmux')

  // NewAgentDialog inline new-session creation wiring
  assert.match(newAgentSrc, /NEW_HERDR_SESSION_VALUE/, 'NewAgentDialog defines new herdr session option')
  assert.match(newAgentSrc, /NEW_TMUX_SESSION_VALUE/, 'NewAgentDialog defines new tmux session option')
  assert.match(newAgentSrc, /createMuxSession/, 'NewAgentDialog reuses shared createMuxSession helper')
  assert.match(newAgentSrc, /resolveHostNewMuxOptions/, 'NewAgentDialog reuses OpenPicker host mux availability helper')
  assert.match(newAgentSrc, /newSessionNameErrorKey/, 'NewAgentDialog reuses OpenPicker name validation helper')
  assert.match(newAgentSrc, /submittingRef/, 'NewAgentDialog guards against rapid duplicate submit clicks')
}

// --- F. Shared hostMuxAvailability / resolveHostNewMuxOptions / newSessionNameErrorKey ---
{
  const pickerLogic = await import(transpileDataUrl(readSrc('../src/terminal/openPickerLogic.ts')))
  const renamePolicy = await import(transpileDataUrl(readSrc('../src/terminal/sessionRenamePolicy.ts')))

  assert.deepEqual(
    pickerLogic.resolveHostNewMuxOptions({ id: 1, capabilities: { herdr: 'installed', tmux: 'installed' } }).map((o) => o.kind),
    ['herdr_new', 'tmux_new'],
  )
  assert.deepEqual(
    pickerLogic.resolveHostNewMuxOptions({ id: 2, capabilities: { herdr: 'missing', tmux: 'installed' } }).map((o) => o.kind),
    ['tmux_new'],
    'missing herdr must omit herdr_new option',
  )
  assert.deepEqual(
    pickerLogic.resolveHostNewMuxOptions({ id: 3, capabilities: { herdr: 'installed', tmux: 'missing' } }).map((o) => o.kind),
    ['herdr_new'],
    'missing tmux must omit tmux_new option',
  )
  assert.deepEqual(
    pickerLogic.resolveHostNewMuxOptions({ id: 4, capabilities: { herdr: 'missing', tmux: 'missing' } }).map((o) => o.kind),
    [],
    'host with neither herdr nor tmux offers no new-session options',
  )
  assert.equal(renamePolicy.newSessionNameErrorKey('herdr_new', ''), '')
  assert.equal(renamePolicy.newSessionNameErrorKey('herdr_new', 'work_01-a'), '')
  assert.equal(renamePolicy.newSessionNameErrorKey('herdr_new', 'bad.name'), 'sessionRename.invalidMux')
  assert.equal(renamePolicy.newSessionNameErrorKey('herdr_new', 'a'.repeat(65)), 'sessionRename.tooLong')
  assert.equal(renamePolicy.newSessionNameErrorKey('tmux_new', 'bad#name'), 'sessionRename.tmuxNoHash')
  assert.equal(renamePolicy.newSessionNameErrorKey('tmux_new', 'bad;'), 'sessionRename.tmuxNoTrailingSemicolon')
}

console.log('mux-icons & ListboxSelect: all tests passed')
