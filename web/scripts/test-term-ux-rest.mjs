import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// Helper module imports
const readsLogStub = toDataUrl(`
  export const readsLog = (name) => !!name && /^(claude|codex|opencode|agy|antigravity|devin|pi(?:[-_]|$))/i.test(name.trim());
`)
const viewSwitchUrl = toDataUrl(
  transpile(readSrc('../src/terminal/viewSwitch.ts')).replace(/from\s+['"]\.\/agents['"]/, `from '${readsLogStub}'`),
)
const copyShortcutUrl = toDataUrl(transpile(readSrc('../src/terminal/copyShortcut.ts')))
const openPickerUrl = toDataUrl(transpile(readSrc('../src/terminal/openPickerLogic.ts')))
const terminalsHomeUrl = toDataUrl(transpile(readSrc('../src/terminal/terminalsHomeState.ts')))

const { findTerminalChatTarget, buildTerminalUrlFromChat, parseTerminalReturnTarget, isSafeAgentsReturnPath } = await import(viewSwitchUrl)
const { shouldShowCopyShortcutHint, buildTerminalContextMenuPlan } = await import(copyShortcutUrl)
const { isSessionAlreadyOpen, filterUnopenedPickerSessions, openAnotherTabChoice } = await import(openPickerUrl)
const { terminalsHomeViewState } = await import(terminalsHomeUrl)

const terminalSrc = readSrc('../src/pages/Terminal.tsx')
const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
const convoSrc = readSrc('../src/terminal/Conversation.tsx')
const openPickerSrc = readSrc('../src/pages/OpenPicker.tsx')
const settingsSrc = readSrc('../src/pages/Settings.tsx')
const recordingsSrc = readSrc('../src/pages/Recordings.tsx')
const keyBarSrc = readSrc('../src/terminal/KeyBar.tsx')
const filesDialogSrc = readSrc('../src/terminal/FilesDialog.tsx')
const termCss = readSrc('../src/styles/terminal.css')
const appCss = readSrc('../src/styles/app.css')
const i18nSrc = readSrc('../src/i18n.ts')

// --- 068: symmetric terminal <-> conversation switch, tmux support, return target ---
{
  // herdr focused agent
  assert.deepEqual(
    findTerminalChatTarget({
      sessionId: 's1',
      ended: false,
      herdr: { t: 'herdr', session: 'default', version: '1', workspaces: [], waiting: 0, focused_pane: 'p1', focused_agent: 'claude' },
    }),
    { s: 's1', pane: 'p1' },
  )
  // tmux focused agent
  assert.deepEqual(
    findTerminalChatTarget({
      sessionId: 's2',
      ended: false,
      meta: { t: 'tmux', session: 'work', workspaces: [], waiting: 0, focused_pane: '%3', focused_agent: 'codex' },
    }),
    { s: 's2', pane: '%3' },
  )
  // tmux unfocused pane falls back to highest-priority supported agent in workspaces
  assert.deepEqual(
    findTerminalChatTarget({
      sessionId: 's3',
      ended: false,
      meta: {
        t: 'tmux',
        session: 'work',
        workspaces: [
          {
            id: 'w1',
            name: 'main',
            agents: [
              { pane_id: '%1', agent: 'bash', status: 'idle', title: '', cwd: '' },
              { pane_id: '%2', agent: 'claude', status: 'idle', title: '', cwd: '' },
              { pane_id: '%4', agent: 'codex', status: 'blocked', title: '', cwd: '' },
            ],
          },
        ],
        waiting: 1,
        focused_pane: '%1',
        focused_agent: '',
      },
    }),
    { s: 's3', pane: '%4' },
  )
  // ended or lost summary -> null
  assert.equal(
    findTerminalChatTarget({
      sessionId: 's1',
      ended: true,
      herdr: { t: 'herdr', session: 'default', version: '1', workspaces: [], waiting: 0, focused_pane: 'p1', focused_agent: 'claude' },
    }),
    null,
  )
  assert.equal(
    findTerminalChatTarget({
      sessionId: 's2',
      ended: false,
      meta: { t: 'tmux', session: 'work', workspaces: [], waiting: 0, focused_pane: '%3', focused_agent: 'claude', lost: true },
    }),
    null,
  )

  // Return URL builder and parser
  const url = buildTerminalUrlFromChat('sess-1', { pane: 'w1:p1', isHerdr: true, returnTo: '/agents?s=sess-1&pane=w1%3Ap1' })
  assert.ok(url.startsWith('/t/sess-1?'))
  const qs = url.slice(url.indexOf('?'))
  assert.deepEqual(parseTerminalReturnTarget(qs), { path: '/agents?s=sess-1&pane=w1%3Ap1', isAgents: true })

  // tmux also preserves pane param so Terminal focuses the right tmux pane/window (C18)
  const tmuxUrl = buildTerminalUrlFromChat('sess-2', { pane: '%5', isHerdr: false, isTmux: true, returnTo: '/agents?s=sess-2&pane=%255' })
  assert.equal(new URLSearchParams(tmuxUrl.slice(tmuxUrl.indexOf('?'))).get('pane'), '%5')
  assert.deepEqual(parseTerminalReturnTarget(tmuxUrl.slice(tmuxUrl.indexOf('?'))), { path: '/agents?s=sess-2&pane=%255', isAgents: true })
  // Plain SSH (no pane) still omits pane param
  const plainUrl = buildTerminalUrlFromChat('sess-3', { isHerdr: false, returnTo: '/agents?s=sess-3' })
  assert.equal(new URLSearchParams(plainUrl.slice(plainUrl.indexOf('?'))).get('pane'), null)

  // Reject unsafe redirect paths
  for (const bad of ['https://evil.example', '//evil.example/agents', '/hosts', '/agents\\foo', '/agents\nfoo']) {
    assert.equal(isSafeAgentsReturnPath(bad), false)
    assert.deepEqual(parseTerminalReturnTarget('?from=' + encodeURIComponent(bad)), { path: '/', isAgents: false })
  }

  // Wiring & unified labels
  assert.match(convoSrc, /\(!canTermView \|\| \(splitShown && !termShown\)\) && dockTerminal\?\.onFull[\s\S]*convo-bar-term/)
  assert.match(terminalSrc, /term-chat-btn/)
  assert.match(terminalSrc, /returnTarget\.isAgents \? 'term\.backToChat' : 'term\.backToHosts'/)
  assert.match(agentsChatSrc, /buildTerminalUrlFromChat/)
  assert.ok(i18nSrc.includes("'term.openChat': '对话'"))
  assert.ok(i18nSrc.includes("'term.openChat': 'Conversation'"))
  assert.ok(i18nSrc.includes("'convo.showTerminal': '终端'"))
  assert.ok(i18nSrc.includes("'convo.showTerminal': 'Terminal'"))
}

// --- 070: copy shortcut hint, terminal shortcut group, right-click menu ---
{
  assert.equal(shouldShowCopyShortcutHint({ isMac: false, isTouch: false, hasSelection: true, alreadyShown: false }), true)
  assert.equal(shouldShowCopyShortcutHint({ isMac: false, isTouch: false, hasSelection: true, alreadyShown: true }), false)
  assert.equal(shouldShowCopyShortcutHint({ isMac: true, isTouch: false, hasSelection: true, alreadyShown: false }), false)
  assert.equal(shouldShowCopyShortcutHint({ isMac: false, isTouch: true, hasSelection: true, alreadyShown: false }), false)
  assert.equal(shouldShowCopyShortcutHint({ isMac: false, isTouch: false, hasSelection: false, alreadyShown: false }), false)

  assert.deepEqual(buildTerminalContextMenuPlan({ isMac: false, hasSelection: true, canPaste: true }), [
    { id: 'copy', disabled: false, keys: ['Ctrl+Shift+C'] },
    { id: 'paste', keys: ['Ctrl+Shift+V'] },
    { id: 'selectText' },
  ])
  assert.deepEqual(buildTerminalContextMenuPlan({ isMac: true, hasSelection: false, canPaste: false }), [
    { id: 'copy', disabled: true, keys: ['⌘C'] },
    { id: 'selectText' },
  ])

  assert.match(terminalSrc, /term\.onSelectionChange/)
  assert.match(terminalSrc, /term-copy-hint/)
  assert.match(terminalSrc, /onContextMenu=\{handleTermContextMenu\}/)
  assert.match(convoSrc, /'pageKeys\.gTerminal'/)
  assert.match(settingsSrc, /data-setting-item="shortcuts-terminal"/)
}

// --- 071: OpenPicker deduplicates running sessions & adds secondary menu ---
{
  const found = {
    running: [
      { id: 't1', kind: 'tmux', name: 'corral-admin', title: '', created_at: 100 },
      { id: 'h1', kind: 'herdr', name: '', title: '', created_at: 101 },
      { id: 'sh1', kind: 'shell', name: '', title: '', created_at: 102 },
    ],
    choose: {
      tmux: true,
      herdr: true,
      unknown: false,
      tmux_sessions: [
        { name: 'corral-admin', windows: 2, attached: true },
        { name: 'build', windows: 1, attached: false },
      ],
      herdr_sessions: [
        { name: 'default', default: true, running: true },
        { name: 'lab', default: false, running: true },
      ],
    },
  }
  assert.equal(isSessionAlreadyOpen(found.running, 'tmux', 'corral-admin'), true)
  assert.equal(isSessionAlreadyOpen(found.running, 'tmux', 'build'), false)
  assert.equal(isSessionAlreadyOpen(found.running, 'herdr', 'default', true), true)
  assert.equal(isSessionAlreadyOpen(found.running, 'herdr', 'lab', false), false)

  const unopened = filterUnopenedPickerSessions(found)
  assert.deepEqual(unopened.tmux.map((s) => s.name), ['build'])
  assert.deepEqual(unopened.herdr.map((s) => s.name), ['lab'])

  assert.deepEqual(openAnotherTabChoice(found.running[0]), { kind: 'tmux', name: 'corral-admin' })
  assert.deepEqual(openAnotherTabChoice(found.running[1]), { kind: 'herdr', name: 'default' })
  assert.equal(openAnotherTabChoice(found.running[2]), null)

  assert.match(openPickerSrc, /filterUnopenedPickerSessions\(found\)/)
  assert.match(openPickerSrc, /picker\.openAnotherTab/)
  assert.ok(appCss.includes('.pick-row-with-menu'))
  assert.ok(i18nSrc.includes("'picker.openAgain': '已打开，再开一个标签'"))
  assert.ok(i18nSrc.includes("'picker.openAnotherTab': '再开一个标签'"))
}

// --- 086: fontSize & keybar scoped by device class (desktop / tablet / phone) ---
{
  const rawPrefsSrc = readSrc('../src/prefs.ts')
  const withoutImports = rawPrefsSrc
    .replace(/^import .* from 'react'\r?\n/m, 'const { useSyncExternalStore } = globalThis.__testDeps;\n')
    .replace(/^import .* from '\.\/api'\r?\n/m, 'const { api, authGen, unauthorized } = globalThis.__testDeps;\n')
    .replace(/^import .* from '\.\/leaveGuard'\r?\n/m, 'const { reloadPage } = globalThis.__testDeps;\n')
    .replace(/^import .* from '\.\/terminal\/themes'\r?\n/m, 'const { resolveScheme } = globalThis.__testDeps;\n')
    .replace(/^import .* from '\.\/terminal\/macro'\r?\n/m, 'const { controlChars } = globalThis.__testDeps;\n')
    .replace(/^import .* from '\.\/terminal\/layout'\r?\n/m, 'const { sanitizeLayout } = globalThis.__testDeps;\n')
  const transpiledPrefs = transpile(withoutImports)
  let inst = 0

  async function runDeviceEnv(kind, remoteSettings) {
    const store = new Map()
    const patches = []
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    }
    globalThis.window = {
      matchMedia(q) {
        if (q === '(pointer: coarse) and (max-width: 599px)') return { matches: kind === 'phone', addEventListener() {} }
        if (q === '(pointer: coarse) and (min-width: 600px)') return { matches: kind === 'tablet', addEventListener() {} }
        return { matches: false, addEventListener() {} }
      },
      addEventListener() {},
      setTimeout: (fn) => setTimeout(fn, 0),
      clearTimeout: (id) => clearTimeout(id),
    }
    globalThis.document = {
      visibilityState: 'visible',
      documentElement: {
        setAttribute() {},
        removeAttribute() {},
        classList: { add() {}, remove() {} },
        style: { setProperty() {} },
      },
      querySelectorAll: () => [],
      addEventListener() {},
    }
    globalThis.requestAnimationFrame = (cb) => { cb(); return 1 }
    globalThis.fetch = async (url, init) => {
      if (url === '/api/me/settings' && init?.method === 'PATCH') {
        patches.push(JSON.parse(init.body))
        return { ok: true, status: 200 }
      }
      throw new Error('unexpected fetch: ' + url)
    }
    globalThis.__testDeps = {
      useSyncExternalStore: () => { throw new Error('unused') },
      api: async () => remoteSettings,
      authGen: () => 1,
      unauthorized: () => {},
      reloadPage: () => {},
      resolveScheme: (id, dark) => ({ id, dark, theme: {} }),
      controlChars: /[\x00-\x1f\x7f]/,
      sanitizeLayout: () => null,
    }
    const mod = await import(toDataUrl(`${transpiledPrefs}\n// dev-${kind}-${++inst}`))
    await mod.syncPrefsFromServer(1)
    return { mod, patches }
  }

  // Desktop sets fontSize=20 & keybar=false -> writes desktop keys
  const desktop = await runDeviceEnv('desktop', {})
  assert.equal(desktop.mod.deviceClass, 'desktop')
  await desktop.mod.setPrefsNow({ fontSize: 20, keybar: false })
  assert.deepEqual(desktop.patches[0].set, { fontSize: 20, keybar: false })

  // Fresh phone signs into same account whose server holds desktop fontSize=20 & keybar=false
  const phone = await runDeviceEnv('phone', { fontSize: 20, keybar: false, termTheme: 'nord' })
  assert.equal(phone.mod.deviceClass, 'phone')
  assert.equal(phone.mod.getPrefs().fontSize, 13, 'phone must keep default 13 instead of desktop 20')
  assert.equal(phone.mod.getPrefs().keybar, true, 'phone must keep default keybar=true instead of desktop false')
  assert.equal(phone.mod.getPrefs().termTheme, 'nord', 'cross-device termTheme still syncs')
  await phone.mod.setPrefsNow({ fontSize: 12, keybar: false })
  assert.deepEqual(phone.patches[0].set, { fontSizePhone: 12, keybarPhone: false })

  // Tablet keeps its own namespace and ignores both desktop and phone
  const tablet = await runDeviceEnv('tablet', { fontSize: 20, fontSizePhone: 12, keybarPhone: false })
  assert.equal(tablet.mod.deviceClass, 'tablet')
  assert.equal(tablet.mod.getPrefs().fontSize, 14)
  assert.equal(tablet.mod.getPrefs().keybar, true)
  await tablet.mod.setPrefsNow({ fontSize: 16 })
  assert.deepEqual(tablet.patches[0].set, { fontSizeTablet: 16 })

  // Settings hints mark sync scope clearly
  assert.ok(settingsSrc.includes("t('settings.fontSizeHint')"))
  assert.ok(settingsSrc.includes("t('settings.keybarHint')"))
  assert.ok(settingsSrc.includes("t('settings.syncedHint')"))
}

// --- 039: recording session name & compressed duration display ---
{
  const start = recordingsSrc.indexOf('export function formatDuration')
  const end = recordingsSrc.indexOf('\ntype Choice =')
  assert.ok(start >= 0 && end > start, 'recording helpers slice found')
  const { recordingSessionLabel, playerDurationInfo } = await import(
    toDataUrl(transpile(recordingsSrc.slice(start, end))),
  )
  assert.deepEqual(recordingSessionLabel({ host_name: 'tmux-box', session_name: 'corral-admin' }), {
    host: 'tmux-box',
    session: 'corral-admin',
    combined: 'tmux-box · corral-admin',
  })
  assert.deepEqual(recordingSessionLabel({ host_name: 'tmux-box', session_name: '' }), {
    host: 'tmux-box',
    session: '',
    combined: 'tmux-box',
  })
  assert.deepEqual(recordingSessionLabel({ host_name: 'tmux-box', session_name: 'tmux-box' }), {
    host: 'tmux-box',
    session: '',
    combined: 'tmux-box',
  })

  assert.deepEqual(playerDurationInfo({ pos: 0, total: 6, actualTotal: 85, skipIdle: true }), {
    compressed: true,
    posText: '0:00',
    totalText: '0:06',
    actualText: '1:25',
  })
  assert.equal(playerDurationInfo({ pos: 0, total: 85, actualTotal: 85, skipIdle: false }).compressed, false)
  assert.equal(playerDurationInfo({ pos: 0, total: 6, actualTotal: 6.2, skipIdle: true }).compressed, false)

  assert.match(recordingsSrc, /recordingSessionLabel\(r\)/)
  assert.match(recordingsSrc, /rec\.compressedDuration/)
}

// --- 044: neutral recording icon with retention tooltip ---
{
  assert.match(terminalSrc, /className="term-rec"[\s\S]*term\.recordingTabDays[\s\S]*<CircleDot/)
  assert.match(termCss, /\.term-rec\s*\{[^}]*color:\s*var\(--term-fg-3\)/)
  assert.equal(/\.term-rec::before\b/.test(termCss), false, 'recording indicator must not draw a permanent red dot')
  assert.match(termCss, /\.term-rec\.is-error\s*\{[^}]*color:\s*var\(--term-danger-text\)/)
}

// --- 061: TerminalsHome loading / error / empty / ready states ---
{
  assert.equal(terminalsHomeViewState(null, false), 'loading')
  assert.equal(terminalsHomeViewState(null, true), 'error')
  assert.equal(terminalsHomeViewState([], false), 'empty')
  assert.equal(terminalsHomeViewState([], true), 'empty')
  assert.equal(terminalsHomeViewState([{ id: 's1' }], false), 'ready')

  assert.match(tabsSrc, /state === 'loading'[\s\S]*common\.loading/)
  assert.match(tabsSrc, /state === 'error'[\s\S]*<LoadError/)
  assert.match(tabsSrc, /state === 'empty'[\s\S]*terms\.none/)
}

// --- 064: single disconnect notice overlaid without shrinking terminal ---
{
  assert.match(terminalSrc, /className=\{'term-body'[\s\S]*term-paused is-overlay/)
  assert.match(terminalSrc, /statusClass !== 's-open' && !paused && <StatusItem><span className="wb-status-label">\{statusText\}<\/span><\/StatusItem>/)
  assert.match(termCss, /\.term-paused\.is-overlay\s*\{[^}]*position:\s*absolute/)
}

// --- 090: phone keybar long key labels fit or ellipsize cleanly ---
{
  const fnMatch = keyBarSrc.match(/export function isLongKeyLabel[\s\S]*?\n\}/)
  assert.ok(fnMatch, 'isLongKeyLabel exported from KeyBar.tsx')
  const { isLongKeyLabel } = await import(toDataUrl(transpile(fnMatch[0])))
  assert.equal(isLongKeyLabel('打招呼'), true)
  assert.equal(isLongKeyLabel('Esc'), false)
  assert.equal(isLongKeyLabel('Ctrl'), false)
  assert.equal(isLongKeyLabel('Enter'), true)
  assert.equal(isLongKeyLabel('换行'), false)

  assert.match(keyBarSrc, /is-long-label/)
  assert.match(keyBarSrc, /pinnedMore \? ' has-more' : ''/)
  assert.match(termCss, /\.kb-key\s*\{[^}]*overflow:\s*hidden/)
  assert.match(termCss, /\.kb-key \.kb-text\s*\{[^}]*text-overflow:\s*ellipsis/)
  assert.match(termCss, /\.kb-key\.is-long-label \.kb-text\s*\{\s*font-size:\s*12px;\s*\}/)
}

// --- 091: tablet tab bar keeps session name visible over host name ---
{
  assert.match(termCss, /\.term-tab-host\s*\{[^}]*flex:\s*0 1000 auto/)
  assert.match(termCss, /\.term-tab-which\s*\{[^}]*flex:\s*0 1 auto/)
}

// --- 016: FilesDialog blocks upload/drop while loading & shows full path on overwrite ---
{
  const canUpMatch = filesDialogSrc.match(/export function canUploadInFilesDialog[\s\S]*?\n\}/)
  const replMatch = filesDialogSrc.match(/export function replaceFilePath[\s\S]*?\n\}/)
  assert.ok(canUpMatch && replMatch)
  const { canUploadInFilesDialog, replaceFilePath } = await import(
    toDataUrl(transpile(`const join = (dir: string, name: string) => (dir === '/' ? '/' + name : dir + '/' + name);\n${canUpMatch[0]}\n${replMatch[0]}`)),
  )
  assert.equal(canUploadInFilesDialog('/home/alice', false), true)
  assert.equal(canUploadInFilesDialog('/home/alice', true), false)
  assert.equal(canUploadInFilesDialog(null, false), false)
  assert.equal(replaceFilePath('/home/alice/docs', 'readme.md'), '/home/alice/docs/readme.md')
  assert.equal(replaceFilePath('/', 'etc.conf'), '/etc.conf')

  assert.match(filesDialogSrc, /disabled=\{!canUpload\}/)
  assert.match(filesDialogSrc, /files\.replaceBody',\s*\{\s*path:\s*replaceFilePath\(dir,\s*f\.name\)\s*\}/)
  assert.ok(i18nSrc.includes("'files.replaceBody': '「{path}」已存在，要用新上传的文件替换它吗？'"))
  assert.ok(i18nSrc.includes("'files.replaceBody': '“{path}” already exists. Replace it with the uploaded file?'"))
}

console.log('term-ux-rest: all tests passed')
