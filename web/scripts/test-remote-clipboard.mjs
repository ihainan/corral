import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

async function transpileTs(code) {
  try {
    const mod = await import('node:module')
    if (typeof mod.stripTypeScriptTypes === 'function') {
      return mod.stripTypeScriptTypes(code, { mode: 'transform' })
    }
  } catch {
    /* fall back to typescript */
  }
  const { default: ts } = await import('typescript-api')
  return ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

// 1. Unit tests for pure OSC 52 parsing, read denial, decision logic, and multiline summary.
const remoteClipJs = await transpileTs(readSrc('../src/terminal/remoteClipboard.ts'))
const {
  REMOTE_COPY_LIMIT,
  isOsc52ReadRequest,
  parseOsc52Write,
  decideRemoteClipboard,
  summarizeRemoteClipboard,
} = await import(toDataUrl(remoteClipJs))

const b64 = (s) => Buffer.from(s, 'utf8').toString('base64')

// Read queries ("?") are unconditionally detected and rejected.
assert.equal(isOsc52ReadRequest('c;?'), true)
assert.equal(isOsc52ReadRequest('p; ? '), true)
assert.equal(isOsc52ReadRequest(';?'), true)
assert.equal(isOsc52ReadRequest('c;' + b64('hello')), false)

assert.equal(parseOsc52Write('c;?'), null, 'OSC 52 read query must be rejected')
assert.equal(parseOsc52Write('c; ? '), null, 'padded OSC 52 read query must be rejected')
assert.equal(parseOsc52Write(';?'), null, 'empty-target OSC 52 read query must be rejected')
assert.equal(parseOsc52Write('c;'), null, 'empty/clear OSC 52 payload must be rejected')
assert.equal(parseOsc52Write('no-semicolon'), null, 'malformed OSC 52 without semicolon rejected')
assert.equal(parseOsc52Write('c;!!!not-base64!!!'), null, 'invalid base64 rejected')
assert.equal(parseOsc52Write('c;' + Buffer.from([0xff, 0xfe]).toString('base64')), null, 'invalid UTF-8 rejected')
assert.equal(parseOsc52Write('c;' + 'A'.repeat(REMOTE_COPY_LIMIT + 4)), null, 'oversized payload rejected')

assert.equal(parseOsc52Write('c;' + b64('echo hello')), 'echo hello')
assert.equal(parseOsc52Write('c;' + b64('你好，世界')), '你好，世界')
assert.equal(parseOsc52Write('c;' + b64('cmd1\ncmd2\n')), 'cmd1\ncmd2\n')

// Three-tier decision matrix.
assert.equal(decideRemoteClipboard('off', false), 'deny')
assert.equal(decideRemoteClipboard('off', true), 'deny', 'off overrides session allow')
assert.equal(decideRemoteClipboard('ask', false), 'ask')
assert.equal(decideRemoteClipboard('ask', true), 'write', 'session allow permits writes in ask mode')
assert.equal(decideRemoteClipboard('allow', false), 'write')
assert.equal(decideRemoteClipboard('allow', true), 'write')

// Preview & multiline/newline summary.
{
  const single = summarizeRemoteClipboard('git status')
  assert.equal(single.preview, 'git status')
  assert.equal(single.charCount, 10)
  assert.equal(single.lineCount, 1)
  assert.equal(single.hasNewline, false)
  assert.equal(single.truncated, false)

  const trailingNl = summarizeRemoteClipboard('rm -rf /tmp/demo\n')
  assert.equal(trailingNl.hasNewline, true, 'trailing LF must flag hasNewline')
  assert.equal(trailingNl.lineCount, 1)
  assert.ok(trailingNl.preview.includes('↵'), 'newline rendered visibly in preview')

  const crOnly = summarizeRemoteClipboard('echo pwned\r')
  assert.equal(crOnly.hasNewline, true, 'CR must also flag hasNewline')

  const multi = summarizeRemoteClipboard('echo line1\r\necho line2\necho line3\n')
  assert.equal(multi.hasNewline, true)
  assert.equal(multi.lineCount, 3)

  const longText = summarizeRemoteClipboard('a'.repeat(120), 40)
  assert.equal(longText.truncated, true)
  assert.equal([...longText.preview].length, 41)
  assert.ok(longText.preview.endsWith('…'))

  const esc = summarizeRemoteClipboard('ok\x1b[31mred')
  assert.equal(esc.preview.includes('\x1b'), false, 'ESC control char must be sanitized in preview')
  assert.ok(esc.preview.includes('␛'))
}

// 2. Runtime tests for prefs.ts default ('ask') and legacy boolean migration.
const rawPrefsSrc = readSrc('../src/prefs.ts')
const strippedPrefs = rawPrefsSrc
  .replace(/^import .* from 'react'\r?\n/m, 'const { useSyncExternalStore } = globalThis.__clipTestDeps;\n')
  .replace(/^import .* from '\.\/api'\r?\n/m, 'const { api, authGen, unauthorized } = globalThis.__clipTestDeps;\n')
  .replace(/^import .* from '\.\/leaveGuard'\r?\n/m, 'const { reloadPage } = globalThis.__clipTestDeps;\n')
  .replace(/^import .* from '\.\/terminal\/themes'\r?\n/m, 'const { resolveScheme } = globalThis.__clipTestDeps;\n')
  .replace(/^import .* from '\.\/terminal\/macro'\r?\n/m, 'const { controlChars } = globalThis.__clipTestDeps;\n')
  .replace(/^import .* from '\.\/terminal\/layout'\r?\n/m, 'const { sanitizeLayout } = globalThis.__clipTestDeps;\n')
const prefsJs = await transpileTs(strippedPrefs)

let prefsInstance = 0
async function loadPrefs(opts = {}) {
  const store = new Map(Object.entries(opts.storage ?? {}))
  const patches = []
  let remoteSettings = opts.remoteSettings ?? {}

  globalThis.localStorage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: (k) => store.delete(k),
  }
  globalThis.window = {
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    addEventListener() {},
    setTimeout: (fn) => setTimeout(fn, 0),
    clearTimeout: (id) => clearTimeout(id),
  }
  globalThis.document = {
    visibilityState: 'visible',
    documentElement: {
      setAttribute() {},
      removeAttribute() {},
      style: { setProperty() {} },
      classList: { add() {}, remove() {} },
    },
    querySelectorAll: () => [],
    addEventListener() {},
  }
  globalThis.fetch = async (url, init) => {
    if (url === '/api/me/settings' && init?.method === 'PATCH') {
      patches.push(JSON.parse(init.body))
      return { ok: true, status: 200 }
    }
    throw new Error(`unexpected fetch: ${url}`)
  }
  globalThis.__clipTestDeps = {
    useSyncExternalStore: (_sub, get) => get(),
    api: async (method, path) => {
      if (method === 'GET' && path === '/api/me/settings') return remoteSettings
      return {}
    },
    authGen: () => 1,
    unauthorized: () => {},
    reloadPage: () => {},
    resolveScheme: () => ({ id: 'corral-dark', dark: true, theme: {} }),
    controlChars: /[\x00-\x1f\x7f]/,
    sanitizeLayout: () => null,
  }

  const mod = await import(toDataUrl(`${prefsJs}\nexport const __id = ${++prefsInstance};`))
  return { mod, store, patches, setRemote: (r) => { remoteSettings = r } }
}

// 2a. Fresh default is 'ask'.
{
  const env = await loadPrefs()
  assert.equal(env.mod.getPrefs().remoteClipboard, 'ask', 'default remoteClipboard must be ask')
}

// 2b. Ambiguous legacy localStorage cache true -> migrates to 'ask' (NOT 'allow').
{
  const env = await loadPrefs({
    storage: {
      'corral.prefs.last': '5',
      'corral.prefs.5': JSON.stringify({ remoteClipboard: true }),
    },
    remoteSettings: {},
  })
  assert.equal(env.mod.getPrefs().remoteClipboard, 'ask', 'ambiguous local cache true must map to ask')
  await env.mod.syncPrefsFromServer(5)
  assert.equal(env.mod.getPrefs().remoteClipboard, 'ask', 'unset server remoteClipboard keeps ask')
}

// 2c. Explicit legacy localStorage cache false -> migrates to 'off'.
{
  const env = await loadPrefs({
    storage: {
      'corral.prefs.last': '6',
      'corral.prefs.6': JSON.stringify({ remoteClipboard: false }),
    },
    remoteSettings: { remoteClipboard: 'off' },
  })
  assert.equal(env.mod.getPrefs().remoteClipboard, 'off', 'legacy local cache false maps to off')
  await env.mod.syncPrefsFromServer(6)
  assert.equal(env.mod.getPrefs().remoteClipboard, 'off')
}

// 2d. Server legacy true (explicitly saved on server) -> migrates to 'allow'; server legacy false -> 'off'.
{
  const env = await loadPrefs({
    remoteSettings: { remoteClipboard: true },
  })
  await env.mod.syncPrefsFromServer(7)
  assert.equal(env.mod.getPrefs().remoteClipboard, 'allow', 'explicit server boolean true maps to allow')

  env.setRemote({ remoteClipboard: false })
  await env.mod.syncPrefsFromServer(8)
  assert.equal(env.mod.getPrefs().remoteClipboard, 'off', 'explicit server boolean false maps to off')
}

// 2e. Saving three-tier mode patches server; resetPrefsSession clears in-memory prefs while keeping device theme.
{
  const env = await loadPrefs({
    storage: { 'corral.theme': 'dark' },
    remoteSettings: {
      remoteClipboard: 'allow',
      customKeys: [{ label: 'deploy', keys: 'echo secret' }],
    },
  })
  await env.mod.syncPrefsFromServer(9)
  assert.equal(env.mod.getPrefs().remoteClipboard, 'allow')
  assert.equal(env.mod.getPrefs().customKeys.length, 1)

  await env.mod.setPrefsNow({ remoteClipboard: 'off' })
  assert.equal(env.patches.at(-1)?.set?.remoteClipboard, 'off')

  env.mod.resetPrefsSession()
  assert.equal(env.mod.getPrefs().remoteClipboard, 'ask', 'resetPrefsSession restores default ask')
  assert.deepEqual(env.mod.getPrefs().customKeys, [], 'resetPrefsSession clears in-memory customKeys')
  assert.equal(env.mod.getPrefs().theme, 'dark', 'resetPrefsSession preserves device theme')
}

// 3. Source wiring & bilingual i18n checks.
const settingsSrc = readSrc('../src/pages/Settings.tsx')
assert.ok(settingsSrc.includes("itemId=\"remoteClipboard\""), 'Settings.tsx exposes remoteClipboard item')
assert.ok(settingsSrc.includes("['off', t('settings.remoteClipboardOff')]"), 'Settings.tsx has off option')
assert.ok(settingsSrc.includes("['ask', t('settings.remoteClipboardAsk')]"), 'Settings.tsx has ask option')
assert.ok(settingsSrc.includes("['allow', t('settings.remoteClipboardAllow')]"), 'Settings.tsx has allow option')

const terminalSrc = readSrc('../src/pages/Terminal.tsx')
assert.ok(terminalSrc.includes('parseOsc52Write(data)'), 'Terminal.tsx parses OSC 52 via parseOsc52Write')
assert.ok(terminalSrc.includes('decideRemoteClipboard('), 'Terminal.tsx decides OSC 52 via decideRemoteClipboard')
assert.ok(terminalSrc.includes('summarizeRemoteClipboard(clipPrompt.text)'), 'Terminal.tsx summarizes pending clipboard text')
assert.ok(terminalSrc.includes('className={\'term-clip-ask\''), 'Terminal.tsx renders non-blocking .term-clip-ask bar')
assert.ok(terminalSrc.includes("t('term.remoteCopyAllow')"), 'Terminal.tsx has Allow button')
assert.ok(terminalSrc.includes("t('term.remoteCopyDeny')"), 'Terminal.tsx has Deny button')
assert.ok(terminalSrc.includes("t('term.remoteCopyAllowSession')"), 'Terminal.tsx has Allow-for-session button')
assert.ok(terminalSrc.includes("t('term.remoteCopyNewlineWarn')"), 'Terminal.tsx shows newline execution warning')

const paneTerminalSrc = readSrc('../src/terminal/PaneTerminal.tsx')
assert.ok(paneTerminalSrc.includes('registerOscHandler(52, () => true)'), 'PaneTerminal.tsx swallows OSC 52')

const i18nSrc = readSrc('../src/i18n.ts')
for (const key of [
  'settings.remoteClipboard',
  'settings.remoteClipboardHint',
  'settings.remoteClipboardOff',
  'settings.remoteClipboardAsk',
  'settings.remoteClipboardAllow',
  'term.remoteCopyPromptRegion',
  'term.remoteCopyPrompt',
  'term.remoteCopyPromptLines',
  'term.remoteCopyNewlineWarn',
  'term.remoteCopyAllow',
  'term.remoteCopyDeny',
  'term.remoteCopyAllowSession',
]) {
  const count = (i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) || []).length
  assert.equal(count, 2, `i18n key ${key} must exist in both zh-CN and en`)
}
assert.ok(i18nSrc.includes('含换行，粘贴到终端会直接执行'), 'zh-CN newline warning must clearly state terminal execution risk')

console.log('remote-clipboard: all tests passed')
