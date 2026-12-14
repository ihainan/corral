import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code, jsx = false) =>
  ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  }).outputText
const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

globalThis.__TEST_REACT__ = React

const openPickerUrl = toDataUrl(transpile(readSrc('../src/terminal/openPickerLogic.ts')))
const renamePolicyUrl = toDataUrl(transpile(readSrc('../src/terminal/sessionRenamePolicy.ts')))
const prefixRefreshUrl = toDataUrl(transpile(readSrc('../src/terminal/tmuxPrefixRefresh.ts')))

const {
  PICKER_PAGE_SIZE,
  PICKER_SEARCH_THRESHOLD,
  paginatePickerSessions,
  filterUnopenedPickerSessions,
  openAnotherTabChoice,
} = await import(openPickerUrl)

const {
  validateTmuxSessionName,
  validateTmuxSocket,
  validateMuxSessionName,
  isDuplicateMuxName,
  tmuxNormalizedPreview,
  matchesRenamedTmuxSession,
} = await import(renamePolicyUrl)

const {
  TMUX_PREFIX_FOCUS_THROTTLE_MS,
  createTmuxPrefixRefresher,
} = await import(prefixRefreshUrl)

// 1. Picker pagination (>100 sessions not truncated, search + Show more 100 at a time)
const many = Array.from({ length: 245 }, (_, i) => ({
  id: `$${i}`,
  name: i === 180 ? 'special space:中文' : `work-${String(i).padStart(3, '0')}`,
  windows: 1,
  attached: false,
}))

assert.equal(PICKER_PAGE_SIZE, 100)
assert.equal(PICKER_SEARCH_THRESHOLD, 10)

const p1 = paginatePickerSessions(many, '', PICKER_PAGE_SIZE)
assert.equal(p1.total, 245)
assert.equal(p1.filteredTotal, 245)
assert.equal(p1.visible.length, 100)
assert.equal(p1.hasMore, true)
assert.equal(p1.remaining, 145)
assert.equal(p1.nextStep, 100)

const p2 = paginatePickerSessions(many, '', PICKER_PAGE_SIZE * 2)
assert.equal(p2.visible.length, 200)
assert.equal(p2.hasMore, true)
assert.equal(p2.remaining, 45)
assert.equal(p2.nextStep, 45)

const p3 = paginatePickerSessions(many, '', PICKER_PAGE_SIZE * 3)
assert.equal(p3.visible.length, 245)
assert.equal(p3.hasMore, false)
assert.equal(p3.remaining, 0)

// Search filters across ALL 245 sessions (even ones beyond the first 100).
const qMatch = paginatePickerSessions(many, '中文', PICKER_PAGE_SIZE)
assert.equal(qMatch.total, 245)
assert.equal(qMatch.filteredTotal, 1)
assert.equal(qMatch.visible[0].id, '$180')
assert.equal(qMatch.visible[0].name, 'special space:中文')
assert.equal(qMatch.hasMore, false)

const qNone = paginatePickerSessions(many, 'does-not-exist', PICKER_PAGE_SIZE)
assert.equal(qNone.filteredTotal, 0)
assert.equal(qNone.visible.length, 0)
assert.equal(qNone.hasMore, false)

// filterUnopenedPickerSessions preserves id field and scopes tmux deduplication by socket (#12).
const unopened = filterUnopenedPickerSessions({
  choose: {
    tmux: true,
    tmux_socket: 'sockB',
    tmux_sessions: [
      { id: '$0', name: 'open-one', windows: 1, attached: true },
      { id: '$1', name: 'work', windows: 1, attached: false },
      { id: '$2', name: 'my space:name', windows: 2, attached: false },
    ],
    herdr: false,
    herdr_sessions: [],
  },
  running: [
    { id: 's1', kind: 'tmux', name: 'open-one', tmux_socket: 'sockB', title: '', created_at: 1 },
    // Old terminal running on sockA must NOT hide "work" on sockB.
    { id: 's2', kind: 'tmux', name: 'work', session_id: '$7', tmux_socket: 'sockA', title: '', created_at: 2 },
  ],
  pending: 'tok',
})
assert.equal(unopened.tmux.length, 2)
assert.equal(unopened.tmux[0].id, '$1')
assert.equal(unopened.tmux[0].name, 'work')
assert.equal(unopened.tmux[1].id, '$2')
assert.equal(unopened.tmux[1].name, 'my space:name')
assert.deepEqual(
  openAnotherTabChoice({ id: 's2', kind: 'tmux', name: 'work', session_id: '$7', tmux_socket: 'sockA', title: '', created_at: 2 }),
  { kind: 'tmux', name: 'work', session_id: '$7', tmux_socket: 'sockA' },
)
// R3 #2: Default socket "" must also be explicitly preserved for "Open another tab".
assert.deepEqual(
  openAnotherTabChoice({ id: 's3', kind: 'tmux', name: 'work', session_id: '$0', tmux_socket: '', title: '', created_at: 3 }),
  { kind: 'tmux', name: 'work', session_id: '$0', tmux_socket: '' },
)

// R3 #3: choiceOf preserves socket (including default "") and session_id for reconnect,
// and rename synchronization matches by (host, socket, session_id) so same-name tabs
// on another socket are untouched.
const stubMod = (body) => toDataUrl(body)
const apiSrc = readSrc('../src/api.ts')
  .replaceAll("'./i18n'", `'${stubMod('export const t = (k) => k; export const hasKey = () => false; export const formatList = (xs) => xs.join(", ");')}'`)
  .replaceAll("'./storage'", `'${stubMod('export const local = { get: () => null, set: () => {}, remove: () => {} };')}'`)
  .replaceAll("'./events'", `'${stubMod('export const emitAuthExpired = () => {};')}'`)
const { choiceOf } = await import(toDataUrl(transpile(apiSrc)))

assert.deepEqual(
  choiceOf({
    id: 't1',
    host_id: 1,
    host_name: 'box',
    state: 'running',
    created_at: 1,
    viewers: 1,
    cols: 80,
    rows: 24,
    title: '',
    persistence: 'tmux',
    mux_session: 'work',
    tmux_session_id: '$0',
    tmux_socket: '',
  }),
  { kind: 'tmux', name: 'work', session_id: '$0', tmux_socket: '' },
)
assert.deepEqual(
  choiceOf({
    id: 't2',
    host_id: 1,
    host_name: 'box',
    state: 'running',
    created_at: 2,
    viewers: 1,
    cols: 80,
    rows: 24,
    title: '',
    persistence: 'tmux',
    mux_session: 'work',
    tmux_session_id: '$9',
    tmux_socket: 'sockA',
  }),
  { kind: 'tmux', name: 'work', session_id: '$9', tmux_socket: 'sockA' },
)

const renameEvtA = {
  id: 'tabA1',
  host_id: 7,
  persistence: 'tmux',
  tmuxSocket: 'sockA',
  tmuxSessionId: '$0',
  oldMuxSession: 'work',
}
assert.equal(
  matchesRenamedTmuxSession(
    { id: 'tabA2', host_id: 7, persistence: 'tmux', mux_session: 'work', tmux_socket: 'sockA', tmux_session_id: '$0' },
    renameEvtA,
  ),
  true,
)
assert.equal(
  matchesRenamedTmuxSession(
    { id: 'tabB1', host_id: 7, persistence: 'tmux', mux_session: 'work', tmux_socket: 'sockB', tmux_session_id: '$0' },
    renameEvtA,
  ),
  false,
)
assert.equal(
  matchesRenamedTmuxSession(
    { id: 'tabDef', host_id: 7, persistence: 'tmux', mux_session: 'work', tmux_socket: '', tmux_session_id: '$0' },
    renameEvtA,
  ),
  false,
)
assert.equal(
  matchesRenamedTmuxSession(
    { id: 'tabAOther', host_id: 7, persistence: 'tmux', mux_session: 'work', tmux_socket: 'sockA', tmux_session_id: '$1' },
    renameEvtA,
  ),
  false,
)

// 2. Tmux session name (#3, #4, #5) & tmux socket (#9, #10, #19) validation
assert.equal(validateTmuxSessionName('hello world'), '')
assert.equal(validateTmuxSessionName('proj.v1:dev'), '')
assert.equal(validateTmuxSessionName('中文 会话'), '')
assert.equal(validateTmuxSessionName('-dash'), '')
assert.equal(validateTmuxSessionName('a;b'), '') // semicolon in middle is allowed
assert.equal(validateTmuxSessionName('a'.repeat(256)), '')
assert.equal(validateTmuxSessionName(''), 'empty')
assert.equal(validateTmuxSessionName('a'.repeat(257)), 'too_long')
assert.equal(validateTmuxSessionName('中'.repeat(86)), 'too_long') // 258 bytes
assert.equal(validateTmuxSessionName('bad\nname'), 'invalid_chars')
assert.equal(validateTmuxSessionName('bad\x1bname'), 'invalid_chars')
assert.equal(validateTmuxSessionName('bad\x00name'), 'invalid_chars')
// #3: reject '#' (tmux format expansion)
assert.equal(validateTmuxSessionName('#{host}'), 'has_hash')
assert.equal(validateTmuxSessionName('#(id)'), 'has_hash')
assert.equal(validateTmuxSessionName('foo#bar'), 'has_hash')
// #4: reject trailing ';'
assert.equal(validateTmuxSessionName('work;'), 'trailing_semicolon')
assert.equal(validateTmuxSessionName(';'), 'trailing_semicolon')
// #5: '.' and ':' preview hint
assert.equal(tmuxNormalizedPreview('app.v1:dev'), 'app_v1_dev')
assert.equal(tmuxNormalizedPreview('plain-name'), null)
// herdr validation remains strict
assert.equal(validateMuxSessionName('bad.name'), 'invalid_chars')
// tmux duplicate detection accounts for '.'/':' -> '_' normalization
assert.equal(isDuplicateMuxName('tmux', 'a.b:c', ['a_b_c']), true)

assert.equal(validateTmuxSocket(''), '')
assert.equal(validateTmuxSocket('work_1.sock-a'), '')
assert.equal(validateTmuxSocket('/tmp/my.sock'), '')
assert.equal(validateTmuxSocket('/' + 'a'.repeat(99)), '')
assert.equal(validateTmuxSocket('-f'), 'invalid')
assert.equal(validateTmuxSocket('..'), 'invalid')
assert.equal(validateTmuxSocket('a;id'), 'invalid')
assert.equal(validateTmuxSocket('$(whoami)'), 'invalid')
assert.equal(validateTmuxSocket('a\nb'), 'invalid')
assert.equal(validateTmuxSocket('/tmp/bad\npath'), 'invalid')
assert.equal(validateTmuxSocket('/tmp/\\141.sock'), 'invalid')
assert.equal(validateTmuxSocket('/tmp/team,dev.sock'), 'invalid')
assert.equal(validateTmuxSocket('/' + 'a'.repeat(100)), 'invalid')

// 3. Prefix key refresh controller: panel always refreshes, focus throttled to 30s,
// preserves previous value on error/empty, updates immediately on change.
assert.equal(TMUX_PREFIX_FOCUS_THROTTLE_MS, 30_000)

let clock = 1_000_000
let fetchCount = 0
let nextResp = { tmux_prefix: 'C-a', refreshed: true }
let shouldFail = false
let currentPrefix = 'C-b'

const refresher = createTmuxPrefixRefresher({
  now: () => clock,
  fetchPrefix: async () => {
    fetchCount++
    if (shouldFail) throw new Error('network error')
    return nextResp
  },
  onPrefix: (p) => {
    currentPrefix = p
  },
})

// Focus triggers first refresh and updates prefix C-b -> C-a.
assert.equal(await refresher.trigger('focus'), true)
assert.equal(fetchCount, 1)
assert.equal(currentPrefix, 'C-a')

// Focus again within 30s is throttled (no extra fetch).
clock += 15_000
assert.equal(await refresher.trigger('focus'), false)
assert.equal(fetchCount, 1)

// Opening shortcut panel bypasses the 30s focus throttle and updates immediately.
nextResp = { tmux_prefix: 'M-a', refreshed: true }
assert.equal(await refresher.trigger('panel'), true)
assert.equal(fetchCount, 2)
assert.equal(currentPrefix, 'M-a')

// Focus after 30s runs again; on failure, previous prefix M-a is preserved.
clock += 30_000
shouldFail = true
assert.equal(await refresher.trigger('focus'), false)
assert.equal(fetchCount, 3)
assert.equal(currentPrefix, 'M-a')

// Empty response also preserves previous prefix M-a.
shouldFail = false
nextResp = { tmux_prefix: '', refreshed: false }
assert.equal(await refresher.trigger('panel'), false)
assert.equal(fetchCount, 4)
assert.equal(currentPrefix, 'M-a')

// Dispose suppresses late updates.
refresher.dispose()
nextResp = { tmux_prefix: 'C-z', refreshed: true }
assert.equal(await refresher.trigger('panel'), false)
assert.equal(currentPrefix, 'M-a')

// 4. Static wiring checks
const hostEditSrc = readSrc('../src/pages/HostEdit.tsx')
assert.match(hostEditSrc, /id="h-tmux-socket"/)
assert.match(hostEditSrc, /tmux_socket:\s*tmuxSocket\.trim\(\)/)

const openPickerSrc = readSrc('../src/pages/OpenPicker.tsx')
assert.match(openPickerSrc, /pick-search-input/)
assert.match(openPickerSrc, /pick-more/)
assert.match(openPickerSrc, /session_id:\s*s\.id/)
assert.match(openPickerSrc, /listed_socket:\s*c\.tmux_socket\s*\?\?\s*''/)
assert.match(openPickerSrc, /sessionRename\.willSaveAs/)
assert.match(openPickerSrc, /pick-banner-err/)
assert.match(openPickerSrc, /pick-title mux-name/)

const connectSrc = readSrc('../src/connect.tsx')
assert.match(connectSrc, /session_list_changed/)

const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
assert.match(newAgentSrc, /tmux_session_id/)
assert.match(newAgentSrc, /tmux_socket/)

// R3 #7 (#18): Unified .mux-name class preserves consecutive spaces with ellipsis truncation
// across all tmux session name locations, verified on actual rendered MenuEntry output.
const appCss = readSrc('../src/styles/app.css')
assert.match(appCss, /\.mux-name\s*\{[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*pre;/)
assert.match(appCss, /\.pick-title\s*\{[^}]*overflow:\s*hidden[^}]*text-overflow:\s*ellipsis[^}]*white-space:\s*pre;/)
const termCss = readSrc('../src/styles/terminal.css')
assert.match(termCss, /\.term-host-name\s*\{[^}]*white-space:\s*pre;/)
assert.match(termCss, /\.term-tab-which\s*\{[^}]*white-space:\s*pre;/)

const termSrc = readSrc('../src/pages/Terminal.tsx')
assert.match(termSrc, /createTmuxPrefixRefresher/)
assert.match(termSrc, /\/tmux-prefix/)
assert.match(termSrc, /labelClassName:\s*'mux-name'/)
assert.match(termSrc, /term-host-name mux-name/)
assert.match(termSrc, /matchesRenamedTmuxSession/)

const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
assert.match(tabsSrc, /term-tab-which mux-name/)
assert.match(tabsSrc, /matchesRenamedTmuxSession/)

const hostsSrc = readSrc('../src/pages/Hosts.tsx')
assert.match(hostsSrc, /hosts-row-title mux-name/)

const convoSrc = readSrc('../src/terminal/Conversation.tsx')
assert.match(convoSrc, /convo-list-title mux-name/)
assert.match(convoSrc, /convo-list-gname mux-name/)
assert.match(convoSrc, /convo-row-tip-val mux-name/)

// Render MenuEntry (used by the mobile terminal switcher menu) and assert the rendered
// element carries .mux-name and preserves consecutive spaces in the tmux session name.
const reactStub = stubMod(
  'const R = globalThis.__TEST_REACT__; export default R; export const { cloneElement, createContext, isValidElement, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } = R;',
)
const reactDomStub = stubMod('export const createPortal = (c) => c;')
const lucideStub = stubMod(
  'const R = globalThis.__TEST_REACT__; const I = () => R.createElement("span"); export const Check = I, ChevronLeft = I, ChevronRight = I, CircleAlert = I, CircleCheck = I, CircleHelp = I, Copy = I, Info = I, TriangleAlert = I, X = I;',
)
const uiSrc = readSrc('../src/components/ui.tsx')
  .replaceAll("'react'", `'${reactStub}'`)
  .replaceAll("'react-dom'", `'${reactDomStub}'`)
  .replaceAll("'lucide-react'", `'${lucideStub}'`)
  .replaceAll("'../api'", `'${stubMod('export const errorText = (e) => String(e);')}'`)
  .replaceAll("'../i18n'", `'${stubMod('export const t = (k) => k; export const subscribeLang = () => () => {};')}'`)
  .replaceAll("'../linkPolicy'", `'${stubMod('export const isPlainPrimaryClick = () => true;')}'`)
  .replaceAll("'../prefs'", `'${stubMod('export const refreshChromeColor = () => {};')}'`)
  .replaceAll("'./AppLink'", `'${stubMod('const R = globalThis.__TEST_REACT__; export const AppLink = ({ children, ...p }) => R.createElement("a", p, children);')}'`)
  // (The real dismissal rule, as its own module: a data: module cannot import a sibling file.)
  .replaceAll("'./popoverScroll'", `'${stubMod(transpile(readSrc('../src/components/popoverScroll.ts')))}'`)
const { MenuEntry } = await import(toDataUrl(`const React = globalThis.__TEST_REACT__\n` + transpile(uiSrc, true)))

const renderedWithHint = renderToStaticMarkup(
  React.createElement(MenuEntry, {
    item: {
      label: 'box · work  a',
      labelClassName: 'mux-name',
      hint: '1 working',
      onSelect: () => {},
    },
    close: () => {},
  }),
)
assert.match(renderedWithHint, /<span class="menu-item-label mux-name">box · work  a<\/span>/)

const renderedNoHint = renderToStaticMarkup(
  React.createElement(MenuEntry, {
    item: {
      label: 'box · work   b',
      labelClassName: 'mux-name',
      onSelect: () => {},
    },
    close: () => {},
  }),
)
assert.match(renderedNoHint, /<span class="menu-item-label mux-name">box · work   b<\/span>/)

console.log('tmux-ext: all tests passed')
