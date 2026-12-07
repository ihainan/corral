import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const prefsPath = fileURLToPath(new URL('../src/prefs.ts', import.meta.url))
const rawPrefsSrc = readFileSync(prefsPath, 'utf8')

// Strip local ESM imports and replace with injectable globals so each test case
// can run the real prefs.ts module in an isolated mocked browser environment.
function buildPrefsModule() {
  const withoutImports = rawPrefsSrc
    .replace(/^import .* from 'react'\r?\n/m, 'const { useSyncExternalStore } = globalThis.__testDeps;\n')
    .replace(/^import .* from '\.\/api'\r?\n/m, 'const { api, authGen, unauthorized } = globalThis.__testDeps;\n')
    .replace(/^import .* from '\.\/leaveGuard'\r?\n/m, 'const { reloadPage } = globalThis.__testDeps;\n')
    .replace(/^import .* from '\.\/terminal\/themes'\r?\n/m, 'const { resolveScheme } = globalThis.__testDeps;\n')
    .replace(/^import .* from '\.\/terminal\/macro'\r?\n/m, 'const { controlChars } = globalThis.__testDeps;\n')
    .replace(/^import .* from '\.\/terminal\/layout'\r?\n/m, 'const { sanitizeLayout } = globalThis.__testDeps;\n')

  const { outputText } = ts.transpileModule(withoutImports, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return outputText
}

const transpiledPrefs = buildPrefsModule()
let instanceCounter = 0

async function loadPrefsEnv(opts = {}) {
  const store = new Map(Object.entries(opts.storage ?? {}))
  const throwStorage = !!opts.throwStorage
  const throwSetItem = !!opts.throwSetItem
  const listeners = new Map()
  const docListeners = new Map()
  const mediaListeners = new Set()
  const attrs = new Map()
  const classes = new Set()
  const rafQueue = []
  const patches = []
  const metaThemeColors = [{ setAttribute(k, v) { this[k] = v } }]
  let systemDark = !!opts.systemDark
  let storageSetCalls = []

  const localStorage = {
    getItem(k) {
      if (throwStorage) throw new Error('storage blocked')
      return store.has(k) ? store.get(k) : null
    },
    setItem(k, v) {
      if (throwStorage || throwSetItem) throw new Error('storage quota exceeded')
      storageSetCalls.push([k, String(v)])
      store.set(k, String(v))
    },
    removeItem(k) {
      if (throwStorage) throw new Error('storage blocked')
      store.delete(k)
    },
  }

  const windowObj = {
    matchMedia(q) {
      if (q === '(prefers-color-scheme: dark)') {
        return {
          get matches() { return systemDark },
          addEventListener(_ev, fn) { mediaListeners.add(fn) },
        }
      }
      return { matches: false, addEventListener() {} }
    },
    addEventListener(ev, fn) {
      if (!listeners.has(ev)) listeners.set(ev, new Set())
      listeners.get(ev).add(fn)
    },
    setTimeout(fn) {
      return setTimeout(fn, 0)
    },
    clearTimeout(id) {
      clearTimeout(id)
    },
  }

  const documentObj = {
    visibilityState: 'visible',
    documentElement: {
      setAttribute(k, v) { attrs.set(k, v) },
      removeAttribute(k) { attrs.delete(k) },
      getAttribute(k) { return attrs.get(k) ?? null },
      classList: {
        add(c) { classes.add(c) },
        remove(c) { classes.delete(c) },
        contains(c) { return classes.has(c) },
      },
    },
    querySelectorAll(sel) {
      return sel === 'meta[name="theme-color"]' ? metaThemeColors : []
    },
    addEventListener(ev, fn) {
      if (!docListeners.has(ev)) docListeners.set(ev, new Set())
      docListeners.get(ev).add(fn)
    },
  }

  const fetchMock = async (url, init) => {
    if (url === '/api/me/settings' && init?.method === 'PATCH') {
      patches.push(JSON.parse(init.body))
      return { ok: true, status: 200 }
    }
    throw new Error(`unexpected fetch: ${url}`)
  }

  globalThis.window = windowObj
  globalThis.document = documentObj
  globalThis.localStorage = localStorage
  globalThis.fetch = fetchMock
  globalThis.requestAnimationFrame = (cb) => {
    rafQueue.push(cb)
    return rafQueue.length
  }

  let remoteSettings = opts.remoteSettings ?? {}
  globalThis.__testDeps = {
    useSyncExternalStore: () => { throw new Error('unused') },
    api: async (method, url) => {
      assert.equal(method, 'GET')
      assert.equal(url, '/api/me/settings')
      return remoteSettings
    },
    authGen: () => 1,
    unauthorized: () => {},
    reloadPage: () => {},
    resolveScheme: (id, dark) => ({ id, dark, theme: {} }),
    controlChars: /[\x00-\x1f\x7f]/,
    sanitizeLayout: () => null,
  }

  const mod = await import(
    `data:text/javascript;base64,${Buffer.from(`${transpiledPrefs}\n// instance ${++instanceCounter}`).toString('base64')}`
  )

  return {
    mod,
    store,
    attrs,
    classes,
    patches,
    metaThemeColors,
    getStorageSetCalls: () => storageSetCalls,
    clearStorageSetCalls: () => { storageSetCalls = [] },
    setRemoteSettings: (s) => { remoteSettings = s },
    dispatchStorage: (ev) => {
      for (const fn of listeners.get('storage') ?? []) fn(ev)
    },
    flushRaf: () => {
      while (rafQueue.length) {
        const fn = rafQueue.shift()
        fn()
      }
    },
    setSystemDark: (d) => {
      systemDark = d
      for (const fn of mediaListeners) fn()
    },
  }
}

// 1. Default without any stored keys: theme is system, follows prefers-color-scheme.
{
  const env = await loadPrefsEnv({ systemDark: false })
  assert.equal(env.mod.getPrefs().theme, 'system')
  assert.equal(env.attrs.get('data-theme'), undefined)
  assert.equal(env.mod.isDark(), false)
  assert.equal(env.store.has(env.mod.THEME_KEY), false)

  env.setSystemDark(true)
  assert.equal(env.mod.isDark(), true)
}

// 2. One-time migration from corral.prefs.last -> corral.prefs.<uid> on startup.
{
  const env = await loadPrefsEnv({
    storage: {
      'corral.prefs.last': '7',
      'corral.prefs.7': JSON.stringify({ theme: 'dark', fontSize: 16 }),
    },
  })
  assert.equal(env.mod.getPrefs().theme, 'dark')
  assert.equal(env.store.get(env.mod.THEME_KEY), 'dark')
  assert.equal(env.attrs.get('data-theme'), 'dark')
  assert.equal(env.mod.isDark(), true)
  assert.equal(env.mod.getPrefs().fontSize, 16)
}

// 3. Account switch with normal storage preserves current device theme (never touches theme).
{
  const env = await loadPrefsEnv({
    storage: {
      'corral.theme': 'light',
      'corral.prefs.last': '7',
      'corral.prefs.7': JSON.stringify({ theme: 'dark', termTheme: 'corral-dark' }),
      'corral.prefs.8': JSON.stringify({ theme: 'dark', fontSize: 13 }),
    },
    remoteSettings: { theme: 'dark', termTheme: 'nord', fontSize: 18 },
  })
  assert.equal(env.mod.getPrefs().theme, 'light')
  await env.mod.syncPrefsFromServer(7)
  assert.equal(env.mod.getPrefs().theme, 'light', 'server theme must be ignored')
  assert.equal(env.mod.getPrefs().termTheme, 'nord', 'termTheme continues syncing')
  assert.equal(env.mod.getPrefs().fontSize, 18)

  await env.mod.setPrefsNow({ theme: 'dark' })
  assert.equal(env.mod.getPrefs().theme, 'dark')

  // Switching to another account keeps this device's current theme.
  env.setRemoteSettings({ theme: 'light', fontSize: 13 })
  await env.mod.syncPrefsFromServer(8)
  assert.equal(env.mod.getPrefs().theme, 'dark')
  assert.equal(env.store.get(env.mod.THEME_KEY), 'dark')
}

// 5. Saving theme never uploads theme to server; saving mixed patch uploads only non-theme fields;
//    theme-switching class transitions cleanly across two animation frames.
{
  const env = await loadPrefsEnv({
    storage: { 'corral.theme': 'light' },
    remoteSettings: { fontSize: 14 },
  })
  await env.mod.syncPrefsFromServer(1)

  // Pure theme change: updates localStorage and DOM, adds theme-switching, sends NO PATCH.
  await env.mod.setPrefsNow({ theme: 'dark' })
  assert.equal(env.mod.getPrefs().theme, 'dark')
  assert.equal(env.store.get(env.mod.THEME_KEY), 'dark')
  assert.equal(env.attrs.get('data-theme'), 'dark')
  assert.equal(env.classes.has('theme-switching'), true)
  env.flushRaf()
  assert.equal(env.classes.has('theme-switching'), false)
  assert.equal(env.patches.length, 0, 'pure theme change must not PATCH /api/me/settings')

  // Mixed change: theme stored locally only; fontSize uploaded without theme.
  await env.mod.setPrefsNow({ theme: 'system', fontSize: 16 })
  assert.equal(env.mod.getPrefs().theme, 'system')
  assert.equal(env.store.get(env.mod.THEME_KEY), 'system')
  assert.equal(env.attrs.get('data-theme'), undefined)
  assert.equal(env.patches.length, 1)
  assert.deepEqual(env.patches[0].set, { fontSize: 16 })
  assert.equal('theme' in env.patches[0].set, false)

  // Per-account local cache does not persist theme either.
  const cachedAccount = JSON.parse(env.store.get('corral.prefs.1'))
  assert.equal('theme' in cachedAccount, false)
}

// 6. Multi-tab sync via storage event on corral.theme (and ignores theme in account cache event).
{
  const env = await loadPrefsEnv({
    storage: { 'corral.theme': 'light' },
    remoteSettings: { fontSize: 14 },
  })
  await env.mod.syncPrefsFromServer(3)
  env.clearStorageSetCalls()

  env.dispatchStorage({ key: env.mod.THEME_KEY, newValue: 'dark' })
  assert.equal(env.mod.getPrefs().theme, 'dark')
  assert.equal(env.mod.isDark(), true)
  assert.equal(env.attrs.get('data-theme'), 'dark')
  assert.equal(env.classes.has('theme-switching'), true)
  env.flushRaf()
  assert.equal(env.classes.has('theme-switching'), false)
  assert.equal(env.getStorageSetCalls().length, 0, 'storage event handler must not write back to localStorage')

  // Removing corral.theme falls back to system.
  env.dispatchStorage({ key: env.mod.THEME_KEY, newValue: null })
  assert.equal(env.mod.getPrefs().theme, 'system')
  assert.equal(env.attrs.get('data-theme'), undefined)

  // Another tab updating corral.prefs.3 with a stale theme field does not override device theme.
  env.dispatchStorage({ key: 'corral.prefs.3', newValue: JSON.stringify({ theme: 'dark', fontSize: 19 }) })
  assert.equal(env.mod.getPrefs().theme, 'system')
  assert.equal(env.mod.getPrefs().fontSize, 19)
}

// 7. Startup migration still returns legacy theme even when localStorage.setItem throws (e.g. quota full).
{
  const env = await loadPrefsEnv({
    throwSetItem: true,
    storage: {
      'corral.prefs.last': '7',
      'corral.prefs.7': JSON.stringify({ theme: 'dark', fontSize: 15 }),
    },
  })
  assert.equal(env.mod.getPrefs().theme, 'dark', 'must return migrated legacy theme even if setItem fails')
  assert.equal(env.attrs.get('data-theme'), 'dark')
  assert.equal(env.store.has(env.mod.THEME_KEY), false)
}

// 8. Account switches preserve current in-memory theme under read-only storage AND unavailable storage.
{
  // Read-only storage where corral.theme already holds 'light': manually picking 'dark'
  // (which cannot be persisted) must NOT revert to 'light' when switching accounts.
  const env = await loadPrefsEnv({
    throwSetItem: true,
    storage: {
      'corral.theme': 'light',
      'corral.prefs.1': JSON.stringify({ fontSize: 14 }),
      'corral.prefs.2': JSON.stringify({ theme: 'light', fontSize: 16 }),
    },
    remoteSettings: { theme: 'light', fontSize: 15 },
  })
  assert.equal(env.mod.getPrefs().theme, 'light')
  await env.mod.syncPrefsFromServer(1)
  await env.mod.setPrefsNow({ theme: 'dark' })
  assert.equal(env.mod.getPrefs().theme, 'dark')
  assert.equal(env.store.get(env.mod.THEME_KEY), 'light', 'storage remained read-only with old value')

  env.setRemoteSettings({ theme: 'light', fontSize: 18 })
  await env.mod.syncPrefsFromServer(2)
  assert.equal(env.mod.getPrefs().theme, 'dark', 'switching account must not revert in-memory theme to stale read-only corral.theme')
  assert.equal(env.mod.getPrefs().fontSize, 18)
}
{
  // Completely unavailable storage (getItem & setItem both throw):
  // switching accounts must keep the in-memory theme instead of resetting to system.
  const env = await loadPrefsEnv({ throwStorage: true, remoteSettings: { theme: 'light', fontSize: 15 } })
  assert.equal(env.mod.getPrefs().theme, 'system')
  await env.mod.setPrefsNow({ theme: 'dark' })
  assert.equal(env.mod.getPrefs().theme, 'dark')

  await env.mod.syncPrefsFromServer(1)
  assert.equal(env.mod.getPrefs().theme, 'dark')
  env.setRemoteSettings({ theme: 'light', fontSize: 13 })
  await env.mod.syncPrefsFromServer(2)
  assert.equal(env.mod.getPrefs().theme, 'dark', 'in-memory theme must survive account switch when storage is unavailable')
}

// 8. Settings.tsx displays per-device theme hint in the shared SettingsCategoryContent used by both modal and page layouts;
//    i18n has zh-CN and en strings; backend api_auth.go keeps theme validation.
const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
assert.ok(
  settingsSrc.includes("label={t('settings.theme')} hint={t('settings.themeHint')}"),
  'Settings.tsx must show settings.themeHint in shared general category',
)
assert.equal(
  (settingsSrc.match(/<SettingsCategoryContent\b/g) || []).length,
  2,
  'Settings.tsx must reuse SettingsCategoryContent in both desktop SettingsWorkbench and mobile SettingsPage',
)
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
assert.equal((i18nSrc.match(/'settings\.themeHint':/g) || []).length, 2, 'settings.themeHint in zh and en')

const goAuthSrc = readFileSync(fileURLToPath(new URL('../../internal/web/api_auth.go', import.meta.url)), 'utf8')
assert.match(goAuthSrc, /"theme":\s+oneOf\("system", "light", "dark"\)/, 'backend theme validation preserved')

console.log('device-theme: all tests passed')
