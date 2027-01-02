// Unit & integration tests for stale-page update notice controller (web/src/updateNotice.ts)
// and reload-loss protection guards across leaveGuard.ts, api.ts, saveFile.ts,
// speech/logic.ts, terminal/connection.ts, and full-page forms (HostEdit, TwoStep, Auth, Settings, AdminSystemSettings).
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function transpileDataUrl(relPath, replacements = {}) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(replacements)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

function loadTs(relPath, replacements = {}) {
  return import(transpileDataUrl(relPath, replacements))
}

function readSrc(relPath) {
  return readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
}

// Minimal browser globals for importing api.ts / saveFile.ts / pageText.ts / connection.ts in Node.
globalThis.localStorage ??= { getItem: () => null, setItem: () => {}, removeItem: () => {} }
if (!globalThis.navigator) {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'en', userAgent: 'Chrome/120' }, configurable: true, writable: true })
}
globalThis.document ??= { documentElement: { lang: 'en' }, addEventListener: () => {}, removeEventListener: () => {} }
const winTarget = new EventTarget()
globalThis.window ??= Object.assign(winTarget, {
  matchMedia: () => ({ matches: false }),
  location: { protocol: 'http:', host: '127.0.0.1:8080', origin: 'http://127.0.0.1:8080' },
  setTimeout,
  clearTimeout,
  setInterval,
  clearInterval,
})
globalThis.location ??= globalThis.window.location

const i18nUrl = transpileDataUrl('../src/i18n.ts')
const apiUrl = transpileDataUrl('../src/api.ts', { './i18n': i18nUrl })
const saveFileUrl = transpileDataUrl('../src/saveFile.ts')
const leaveGuardUrl = transpileDataUrl('../src/leaveGuard.ts')
const sendTextUrl = transpileDataUrl('../src/terminal/sendText.ts')
const speechLogicUrl = transpileDataUrl('../src/speech/logic.ts', { '../terminal/sendText': sendTextUrl })
const pageTextUrl = transpileDataUrl('../src/pages/pageText.ts', { '../i18n': i18nUrl, '../api': apiUrl })

const { AUTO_RELOAD_HIDDEN_MS, AUTO_RELOAD_RETURN_WINDOW_MS, createUpdateNoticeController } = await loadTs('../src/updateNotice.ts')
const leaveGuard = await import(leaveGuardUrl)
const apiMod = await import(apiUrl)
const saveFileMod = await import(saveFileUrl)
const speechLogic = await import(speechLogicUrl)
const pageText = await import(pageTextUrl)

assert.equal(AUTO_RELOAD_HIDDEN_MS, 30 * 60 * 1000)
assert.equal(AUTO_RELOAD_RETURN_WINDOW_MS, 10 * 1000)

const flush = async () => {
  await Promise.resolve()
  await Promise.resolve()
  await Promise.resolve()
}

function makeHarness(overrides = {}) {
  let now = 1_000_000
  let hidden = false
  let drafts = false
  let dialog = false
  let blocker = null
  let confirmOpen = false
  let nextFetched = '0.3.1'
  let savedRecord = null
  let consumedRecord = overrides.initialRecord ?? null
  let toastCount = 0
  let hideToastCount = 0
  let reloadCount = 0
  let fetchCount = 0
  const fetchSignals = []
  const logs = []

  const ctl = createUpdateNoticeController({
    loaded: overrides.loaded ?? '0.3.1',
    autoReloadReturnWindowMs: overrides.autoReloadReturnWindowMs,
    now: () => now,
    isHidden: () => hidden,
    hasDrafts: overrides.hasDrafts ?? (() => drafts),
    hasOpenDialog: overrides.hasOpenDialog ?? (() => dialog),
    activeBlocker: overrides.activeBlocker ?? (() => blocker),
    isReloadConfirmOpen: () => confirmOpen,
    fetchVersion: async (signal) => {
      fetchCount++
      fetchSignals.push(signal)
      if (overrides.onFetch) return overrides.onFetch(signal, fetchCount)
      return nextFetched
    },
    showToast: () => {
      toastCount++
    },
    hideToast: () => {
      hideToastCount++
    },
    reload: () => {
      reloadCount++
    },
    log: (entry) => logs.push(entry),
    saveReloadRecord: (rec) => {
      savedRecord = rec
    },
    consumeReloadRecord: () => {
      const r = consumedRecord
      consumedRecord = null
      return r
    },
  })

  return {
    ctl,
    logs,
    fetchSignals,
    advance: (ms) => { now += ms },
    setHidden: (v) => { hidden = v },
    setDrafts: (v) => { drafts = v },
    setDialog: (v) => { dialog = v },
    setBlocker: (v) => { blocker = v },
    setConfirmOpen: (v) => { confirmOpen = v },
    setNextFetched: (v) => { nextFetched = v },
    get toastCount() { return toastCount },
    get hideToastCount() { return hideToastCount },
    get reloadCount() { return reloadCount },
    get fetchCount() { return fetchCount },
    get savedRecord() { return savedRecord },
  }
}

// 1. Initial prompt + duplicate version event stays single; dismiss + visibilitychange re-prompts.
{
  const h = makeHarness()
  h.ctl.onVersion('0.3.1')
  assert.equal(h.toastCount, 0)
  assert.equal(h.logs.length, 0)

  h.ctl.onVersion('0.3.2')
  assert.equal(h.toastCount, 1)
  assert.deepEqual(h.logs[0], { action: 'prompt', from: '0.3.1', to: '0.3.2' })

  h.ctl.onVersion('0.3.2')
  assert.equal(h.toastCount, 1)

  h.ctl.onToastDismiss()
  h.ctl.onVersion('0.3.2')
  assert.equal(h.toastCount, 1)

  h.setNextFetched('0.3.2')
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(5 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await flush()
  assert.equal(h.toastCount, 2)
  assert.equal(h.reloadCount, 0)
  assert.deepEqual(h.logs[1], {
    action: 'reprompt',
    from: '0.3.1',
    to: '0.3.2',
    hiddenMs: 5 * 60 * 1000,
  })
}

// 2. Boundary: 29m59s in background does NOT auto-reload; 30m00s DOES auto-reload after fresh check.
{
  const h = makeHarness()
  h.setNextFetched('0.3.2')
  h.ctl.onVersion('0.3.2')
  h.ctl.onToastDismiss()

  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(AUTO_RELOAD_HIDDEN_MS - 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await flush()
  assert.equal(h.reloadCount, 0, '29m59s must not auto-reload')
  assert.equal(h.toastCount, 2, '29m59s re-prompts instead')

  h.ctl.onToastDismiss()
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(AUTO_RELOAD_HIDDEN_MS)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  assert.equal(h.reloadCount, 0, 'must wait for fresh check before auto-reloading')
  await flush()
  assert.equal(h.reloadCount, 1, '30m00s with no draft/dialog/blocker must auto-reload after fresh check')
  assert.deepEqual(h.logs.at(-1), {
    action: 'auto-reload',
    from: '0.3.1',
    to: '0.3.2',
    hiddenMs: AUTO_RELOAD_HIDDEN_MS,
  })
  assert.equal(h.savedRecord?.from, '0.3.1')
  assert.equal(h.savedRecord?.to, '0.3.2')
  assert.equal(h.savedRecord?.hiddenMs, AUTO_RELOAD_HIDDEN_MS)
}

// 3. Update deployed WHILE page was in background for >= 30 min -> /api/bootstrap detects it -> auto-reloads.
{
  const h = makeHarness()
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(35 * 60 * 1000)
  h.setNextFetched('0.3.3')
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)
  assert.equal(h.reloadCount, 1, 'async bootstrap version check after >=30m background must auto-reload')
  assert.equal(h.toastCount, 0, 'clean auto-reload does not flash redundant toast')
  assert.deepEqual(h.logs.at(-1), {
    action: 'auto-reload',
    from: '0.3.1',
    to: '0.3.3',
    hiddenMs: 35 * 60 * 1000,
  })
}

// 4. Draft blocks auto-reload after >= 30 min and prompts instead (logging both versions).
{
  const h = makeHarness()
  h.setDrafts(true)
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(40 * 60 * 1000)
  h.setNextFetched('0.3.4')
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(h.reloadCount, 0, 'unsent draft must block auto-reload')
  assert.equal(h.toastCount, 1, 'deferred auto-reload must show prompt')
  assert.deepEqual(h.logs.at(-1), {
    action: 'defer-draft',
    from: '0.3.1',
    to: '0.3.4',
    hiddenMs: 40 * 60 * 1000,
  })
}

// 5. Open dialog blocks auto-reload after >= 30 min and prompts instead (logging both versions).
{
  const h = makeHarness()
  h.setNextFetched('0.3.5')
  h.ctl.onVersion('0.3.5')
  h.ctl.onToastDismiss()
  h.setDialog(true)
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(45 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await flush()
  assert.equal(h.reloadCount, 0, 'open dialog must block auto-reload')
  assert.equal(h.toastCount, 2, 'deferred auto-reload must re-prompt')
  assert.deepEqual(h.logs.at(-1), {
    action: 'defer-dialog',
    from: '0.3.1',
    to: '0.3.5',
    hiddenMs: 45 * 60 * 1000,
  })
}

// 6. Reloaded page logs auto-reloaded with both old (from) and new (to) versions.
{
  const h = makeHarness({
    loaded: '0.3.3',
    initialRecord: { from: '0.3.1', to: '0.3.3', hiddenMs: 35 * 60 * 1000, at: 999_000 },
  })
  assert.equal(h.logs.length, 1)
  assert.deepEqual(h.logs[0], {
    action: 'auto-reloaded',
    from: '0.3.1',
    to: '0.3.3',
    expectedTo: '0.3.3',
    hiddenMs: 35 * 60 * 1000,
  })
}

// 7. Toast still visible (not dismissed) when hidden >= 30 min -> auto-reloads if clean, no duplicate toast if draft.
{
  const h = makeHarness()
  h.setNextFetched('0.3.6')
  h.ctl.onVersion('0.3.6')
  assert.equal(h.toastCount, 1)

  h.setDrafts(true)
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(31 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await flush()
  assert.equal(h.reloadCount, 0)
  assert.equal(h.toastCount, 1, 'must not duplicate already-visible toast when deferred')

  h.setDrafts(false)
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(31 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await flush()
  assert.equal(h.reloadCount, 1, 'auto-reloads once draft is cleared and returned after >=30m')
}

// 8. VERSION_EVENT arriving while hidden does not prompt until visible.
{
  const h = makeHarness()
  h.setNextFetched('0.3.7')
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.ctl.onVersion('0.3.7')
  assert.equal(h.toastCount, 0, 'must not show toast while hidden')
  h.advance(2 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await flush()
  assert.equal(h.toastCount, 1)
  assert.deepEqual(h.logs[0], { action: 'prompt', from: '0.3.1', to: '0.3.7', hiddenMs: 2 * 60 * 1000 })
}

// 9. X-Corral-Version VERSION_EVENT arriving during wake-up /api/bootstrap uses pending return hiddenMs cleanly.
{
  let hRef
  const h = makeHarness({
    onFetch: async () => {
      hRef.ctl.onVersion('0.3.8')
      return '0.3.8'
    },
  })
  hRef = h
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(32 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await flush()
  assert.equal(h.reloadCount, 1, 'must auto-reload exactly once even when VERSION_EVENT fires during bootstrap')
  assert.equal(h.toastCount, 0, 'must not flash redundant toast when VERSION_EVENT fires during bootstrap before auto-reload')
  assert.equal(h.logs.filter((l) => l.action === 'auto-reload').length, 1)
}

// --- Round 2 reload-loss protection tests (each asserts: NO reload, ONLY prompt) ---

// 10. Unpersisted plain shell terminal blocks auto-reload (prompt only); ended plain shell or herdr/tmux allows reload.
{
  let plainActive = true
  const off = leaveGuard.registerReloadBlocker('plain-terminal', () => plainActive)
  try {
    const h = makeHarness({
      hasDrafts: () => leaveGuard.hasTrackedDrafts(),
      activeBlocker: () => leaveGuard.activeReloadBlocker(),
    })
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.3.9')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(h.reloadCount, 0, 'active plain shell must block auto-reload')
    assert.equal(h.toastCount, 1, 'active plain shell must show update prompt instead')
    assert.deepEqual(h.logs.at(-1), {
      action: 'defer-plain-terminal',
      from: '0.3.1',
      to: '0.3.9',
      hiddenMs: 35 * 60 * 1000,
    })

    // Once plain shell ends, >= 30 min return auto-reloads cleanly.
    plainActive = false
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await flush()
    assert.equal(h.reloadCount, 1, 'ended plain shell must no longer block auto-reload')
  } finally {
    off()
  }

  // Verify TermConnection.isPlainShell() detects { t: 'meta', persistence: 'none' } and clears on herdr/dispose.
  const storageStubUrl = `data:text/javascript;base64,${Buffer.from('export const clearUserStorage = () => {}; export const setStorageUser = () => {};').toString('base64')}`
  const connMod = await loadTs('../src/terminal/connection.ts', {
    '../leaveGuard': leaveGuardUrl,
    '../storage': storageStubUrl,
  })
  let lastWs = null
  class FakeWS {
    static OPEN = 1
    readyState = 1
    constructor() {
      lastWs = this
    }
    send() {}
    close() {
      this.readyState = 3
    }
  }
  const origWS = globalThis.WebSocket
  const origDocAdd = globalThis.document.addEventListener
  const origDocRm = globalThis.document.removeEventListener
  globalThis.WebSocket = FakeWS
  globalThis.document.addEventListener = () => {}
  globalThis.document.removeEventListener = () => {}
  try {
    const conn = new connMod.TermConnection('sess-plain-1', {
      onReset: () => true,
      onData: () => true,
      onStatus: () => {},
      onEnd: () => {},
      onLatency: () => {},
    })
    assert.equal(conn.isPlainShell(), false, 'before meta, persistence is unknown')
    lastWs.onmessage?.({ data: JSON.stringify({ t: 'meta', persistence: 'none' }) })
    assert.equal(conn.isPlainShell(), true, 'plain shell meta marks connection non-recoverable')
    lastWs.onmessage?.({ data: JSON.stringify({ t: 'herdr', session: 'default', focused_pane: 'p1', workspaces: [] }) })
    assert.equal(conn.isPlainShell(), false, 'herdr session is recoverable')
    lastWs.onmessage?.({ data: JSON.stringify({ t: 'meta', persistence: 'none' }) })
    assert.equal(conn.isPlainShell(), true)
    conn.dispose()
    assert.equal(conn.isPlainShell(), false, 'disposed plain shell no longer blocks reload')
  } finally {
    globalThis.WebSocket = origWS
    globalThis.document.addEventListener = origDocAdd
    globalThis.document.removeEventListener = origDocRm
  }
}

// 11. Active file upload (postFile / uploadFile) blocks auto-reload (prompt only), clears when upload finishes.
{
  let lastXhr = null
  class FakeXHR {
    upload = {}
    status = 200
    responseText = '{"path":"/tmp/a.txt"}'
    open() {}
    send() {
      lastXhr = this
    }
    abort() {
      this.onabort?.()
    }
    getResponseHeader() {
      return null
    }
  }
  const origXHR = globalThis.XMLHttpRequest
  const origFD = globalThis.FormData
  globalThis.XMLHttpRequest = FakeXHR
  globalThis.FormData = class { append() {} }
  try {
    assert.equal(apiMod.hasActiveUploads(), false)
    const uploadPromise = apiMod.postFile('/api/sessions/s1/upload', new Blob(['hello']))
    assert.equal(apiMod.hasActiveUploads(), true, 'in-flight postFile sets hasActiveUploads()')

    const h = makeHarness({
      hasDrafts: () => leaveGuard.hasTrackedDrafts(),
      activeBlocker: () => leaveGuard.activeReloadBlocker() ?? (apiMod.hasActiveUploads() || saveFileMod.hasActiveDownloads() ? 'transfer' : null),
    })
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.3.10')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(h.reloadCount, 0, 'in-flight file upload must block auto-reload')
    assert.equal(h.toastCount, 1, 'in-flight file upload must prompt instead')
    assert.deepEqual(h.logs.at(-1), {
      action: 'defer-transfer',
      from: '0.3.1',
      to: '0.3.10',
      hiddenMs: 35 * 60 * 1000,
    })

    lastXhr.onload()
    await uploadPromise
    assert.equal(apiMod.hasActiveUploads(), false, 'completed postFile clears hasActiveUploads()')
  } finally {
    globalThis.XMLHttpRequest = origXHR
    globalThis.FormData = origFD
  }
}

// 12. Active file download (saveURL streaming download) blocks auto-reload (prompt only), clears when stream ends.
{
  let releaseStream
  const origPicker = globalThis.window.showSaveFilePicker
  const origFetch = globalThis.fetch
  globalThis.window.showSaveFilePicker = async () => ({
    name: 'archive.tar.gz',
    createWritable: async () => ({ write: async () => {}, close: async () => {} }),
  })
  globalThis.fetch = async () => ({
    ok: true,
    body: {
      pipeTo: () => new Promise((resolve) => { releaseStream = resolve }),
    },
  })
  try {
    assert.equal(saveFileMod.hasActiveDownloads(), false)
    const dlPromise = saveFileMod.saveURL('archive.tar.gz', '/api/sessions/s1/files/download?path=archive.tar.gz')
    await new Promise((r) => setTimeout(r, 10))
    assert.equal(saveFileMod.hasActiveDownloads(), true, 'streaming saveURL sets hasActiveDownloads()')

    const h = makeHarness({
      hasDrafts: () => leaveGuard.hasTrackedDrafts(),
      activeBlocker: () => leaveGuard.activeReloadBlocker() ?? (apiMod.hasActiveUploads() || saveFileMod.hasActiveDownloads() ? 'transfer' : null),
    })
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.3.11')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(h.reloadCount, 0, 'in-flight file download must block auto-reload')
    assert.equal(h.toastCount, 1, 'in-flight file download must prompt instead')
    assert.deepEqual(h.logs.at(-1), {
      action: 'defer-transfer',
      from: '0.3.1',
      to: '0.3.11',
      hiddenMs: 35 * 60 * 1000,
    })

    releaseStream()
    const saved = await dlPromise
    assert.equal(saved.how, 'saved')
    assert.equal(saveFileMod.hasActiveDownloads(), false, 'completed saveURL clears hasActiveDownloads()')
  } finally {
    globalThis.window.showSaveFilePicker = origPicker
    globalThis.fetch = origFetch
  }
}

// 13. Queued file transfers (FilesDialog / AgentsChat / Terminal upload queue) block auto-reload (prompt only).
{
  const queue = [{ id: 1, state: 'wait' }]
  const off = leaveGuard.registerReloadBlocker('transfer', () => queue.length > 0)
  try {
    const h = makeHarness({
      hasDrafts: () => leaveGuard.hasTrackedDrafts(),
      activeBlocker: () => leaveGuard.activeReloadBlocker(),
    })
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.3.12')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(h.reloadCount, 0, 'non-empty transfer queue must block auto-reload')
    assert.equal(h.toastCount, 1, 'non-empty transfer queue must prompt instead')
    assert.deepEqual(h.logs.at(-1), {
      action: 'defer-transfer',
      from: '0.3.1',
      to: '0.3.12',
      hiddenMs: 35 * 60 * 1000,
    })
  } finally {
    off()
  }
}

// 14. Active dictation or recording (starting / recording / transcribing / interrupted / pending) blocks auto-reload (prompt only).
{
  const anchor = { draftKey: 'agents k1', snapshot: '', selectionStart: 0, selectionEnd: 0 }
  const audio = { blob: new Blob(['wav']), durationMs: 2500 }
  const activeStates = [
    { phase: 'starting', anchor },
    { phase: 'recording', anchor, elapsedMs: 1200, maxSeconds: 120, rms: 0.2, nearLimit: false },
    { phase: 'transcribing', anchor, audio, retryCount: 0 },
    { phase: 'interrupted', anchor, audio },
    { phase: 'pending', text: 'transcribed text' },
  ]
  let curState = speechLogic.INITIAL_DICTATION_STATE
  const off = leaveGuard.registerReloadBlocker(
    'dictation',
    () => speechLogic.isDictationActive(curState) || speechLogic.hasUnsavedDictation(curState),
  )
  try {
    for (const st of activeStates) {
      curState = st
      const h = makeHarness({
        hasDrafts: () => leaveGuard.hasTrackedDrafts(),
        activeBlocker: () => leaveGuard.activeReloadBlocker(),
      })
      h.setHidden(true)
      h.ctl.onVisibilityChange()
      h.advance(35 * 60 * 1000)
      h.setNextFetched('0.3.13')
      h.setHidden(false)
      h.ctl.onVisibilityChange()
      await Promise.resolve()
      await Promise.resolve()
      assert.equal(h.reloadCount, 0, `dictation phase "${st.phase}" must block auto-reload`)
      assert.equal(h.toastCount, 1, `dictation phase "${st.phase}" must prompt instead`)
      assert.equal(h.logs.at(-1)?.action, 'defer-dictation')
    }
    // Idle dictation must not block auto-reload.
    curState = speechLogic.INITIAL_DICTATION_STATE
    assert.equal(leaveGuard.activeReloadBlocker(), null)
  } finally {
    off()
  }
}

// 15. Add Host full-page form with unsaved edits blocks auto-reload (prompt only).
{
  const baseAdd = {
    editing: false,
    loaded: true,
    savedConn: null,
    initialCredentialId: 7,
    name: '',
    address: '',
    port: '22',
    username: '',
    auth: 'key',
    credentialId: 7, // URL pre-selected / initial key must NOT count as dirty
    jumpId: null,
    tmuxSocket: '',
    password: '',
    generatedKeyCount: 0,
  }
  assert.equal(pageText.hasUnsavedHostFormChanges(baseAdd), false, 'clean Add Host form is not dirty')
  const dirtyAdd = { ...baseAdd, address: '10.0.0.42' }
  assert.equal(pageText.hasUnsavedHostFormChanges(dirtyAdd), true, 'typed host address marks Add Host form dirty')

  let formState = dirtyAdd
  const off = leaveGuard.registerDraftCheck(() => pageText.hasUnsavedHostFormChanges(formState), { alwaysConfirm: true })
  try {
    assert.equal(leaveGuard.hasTrackedDrafts(), true)
    assert.equal(leaveGuard.hasMandatoryDrafts(), true)
    const h = makeHarness({
      hasDrafts: () => leaveGuard.hasTrackedDrafts(),
      activeBlocker: () => leaveGuard.activeReloadBlocker(),
    })
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.3.14')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(h.reloadCount, 0, 'dirty Add Host form must block auto-reload')
    assert.equal(h.toastCount, 1, 'dirty Add Host form must prompt instead')
    assert.deepEqual(h.logs.at(-1), {
      action: 'defer-draft',
      from: '0.3.1',
      to: '0.3.14',
      hiddenMs: 35 * 60 * 1000,
    })
  } finally {
    off()
  }
}

// 16. Edit Host full-page form with unsaved edits (name or connection fields) blocks auto-reload (prompt only).
{
  const savedConn = {
    address: '10.0.0.11',
    port: '22',
    username: 'operator',
    auth: 'key',
    credentialId: 3,
    jumpId: null,
    tmuxSocket: '',
  }
  const cleanEdit = {
    editing: true,
    loaded: true,
    savedName: 'alpha-node',
    savedConn,
    name: 'alpha-node',
    ...savedConn,
    password: '',
    generatedKeyCount: 0,
  }
  assert.equal(pageText.hasUnsavedHostFormChanges({ ...cleanEdit, loaded: false, name: 'changed' }), false, 'unloaded Edit Host form is not dirty')
  assert.equal(pageText.hasUnsavedHostFormChanges(cleanEdit), false, 'unchanged Edit Host form is not dirty')
  assert.equal(pageText.hasUnsavedHostFormChanges({ ...cleanEdit, name: 'alpha-node-2' }), true, 'edited host name marks Edit Host dirty')
  assert.equal(pageText.hasUnsavedHostFormChanges({ ...cleanEdit, port: '2222' }), true, 'edited port marks Edit Host dirty')
  assert.equal(pageText.hasUnsavedHostFormChanges({ ...cleanEdit, generatedKeyCount: 1 }), true, 'generated unsaved key marks Edit Host dirty')

  let editState = { ...cleanEdit, name: 'alpha-node-2' }
  const off = leaveGuard.registerDraftCheck(() => pageText.hasUnsavedHostFormChanges(editState), { alwaysConfirm: true })
  try {
    const h = makeHarness({
      hasDrafts: () => leaveGuard.hasTrackedDrafts(),
      activeBlocker: () => leaveGuard.activeReloadBlocker(),
    })
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.3.15')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(h.reloadCount, 0, 'dirty Edit Host form must block auto-reload')
    assert.equal(h.toastCount, 1, 'dirty Edit Host form must prompt instead')
    assert.equal(h.logs.at(-1)?.action, 'defer-draft')
  } finally {
    off()
  }
}

// 17. Wiring verification across all non-recoverable blockers & full-page forms.
{
  const terminalSrc = readSrc('../src/pages/Terminal.tsx')
  assert.match(terminalSrc, /registerReloadBlocker\(\s*'plain-terminal'/, 'Terminal.tsx registers plain-terminal reload blocker')
  assert.match(terminalSrc, /registerReloadBlocker\(\s*'transfer'/, 'Terminal.tsx registers transfer reload blocker for upload queue')

  const filesSrc = readSrc('../src/terminal/FilesDialog.tsx')
  assert.match(filesSrc, /registerReloadBlocker\(\s*'transfer'/, 'FilesDialog.tsx registers transfer reload blocker for upload queue')

  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(agentsChatSrc, /registerReloadBlocker\(\s*'transfer'/, 'AgentsChat.tsx registers transfer reload blocker for composer upload queue')

  const dictSrc = readSrc('../src/speech/useDictation.ts')
  assert.match(dictSrc, /registerReloadBlocker\(\s*'dictation'/, 'useDictation.ts registers dictation reload blocker')

  const appSrc = readSrc('../src/app.tsx')
  assert.match(appSrc, /activeReloadBlocker\(\)/, 'app.tsx checks activeReloadBlocker()')
  assert.match(appSrc, /hasActiveUploads\(\)/, 'app.tsx checks hasActiveUploads()')
  assert.match(appSrc, /hasActiveDownloads\(\)/, 'app.tsx checks hasActiveDownloads()')

  const hostEditSrc = readSrc('../src/pages/HostEdit.tsx')
  assert.match(hostEditSrc, /registerDraftCheck\(\(\) => hasUnsavedFormRef\.current,\s*\{\s*alwaysConfirm:\s*true\s*\}\)/, 'HostEdit.tsx wires registerDraftCheck')

  const twoStepSrc = readSrc('../src/pages/TwoStep.tsx')
  assert.match(twoStepSrc, /registerDraftCheck\(\(\) => hasUnsavedTwoStepRef\.current,\s*\{\s*alwaysConfirm:\s*true\s*\}\)/, 'RequireTwoStepPage wires registerDraftCheck')

  const authSrc = readSrc('../src/pages/Auth.tsx')
  assert.match(authSrc, /registerDraftCheck\(\(\) => loginDirtyRef\.current,\s*\{\s*alwaysConfirm:\s*true\s*\}\)/, 'LoginPage wires registerDraftCheck')
  assert.match(authSrc, /registerDraftCheck\(\(\) => true,\s*\{\s*alwaysConfirm:\s*true\s*\}\)/, 'CodeStep wires registerDraftCheck')
  assert.match(authSrc, /registerDraftCheck\(\(\) => accountDirtyRef\.current,\s*\{\s*alwaysConfirm:\s*true\s*\}\)/, 'AccountForm wires registerDraftCheck')
  assert.match(authSrc, /registerDraftCheck\(\(\) => pwDirtyRef\.current,\s*\{\s*alwaysConfirm:\s*true\s*\}\)/, 'NewPasswordPage wires registerDraftCheck')

  const settingsSrc = readSrc('../src/pages/Settings.tsx')
  assert.match(settingsSrc, /registerDraftCheck\(\(\) => hasDirtyRef\.current,\s*\{\s*alwaysConfirm:\s*true\s*\}\)/, 'Settings.tsx keeps registerDraftCheck')

  const adminSysSrc = readSrc('../src/pages/AdminSystemSettings.tsx')
  assert.match(adminSysSrc, /registerDraftCheck\(\(\) => anyDirtyRef\.current,\s*\{\s*alwaysConfirm:\s*true\s*\}\)/, 'AdminSystemSettings.tsx keeps registerDraftCheck')
}

// --- Round 3 regression tests (P1-1, P2-1, P2-2, P2-3, P2-4, P3) ---

// 18. P1-1: Hidden <Activity mode="hidden"> tab keeps dictation draft + reload protection until truly gone (no leak on unmount).
{
  const hooksModSrc = `
    let hookSlots = []
    let hookIdx = 0
    let effectSlots = []
    let currentContextValues = new Map()
    export function __resetHooks() {
      hookSlots = []
      hookIdx = 0
      effectSlots = []
    }
    export function __beginRender() {
      hookIdx = 0
    }
    export function __setContext(ctx, val) {
      currentContextValues.set(ctx, val)
    }
    export function __flushEffects() {
      for (const slot of effectSlots) {
        if (!slot.shouldRun) continue
        slot.shouldRun = false
        if (typeof slot.cleanup === 'function') {
          slot.cleanup()
          slot.cleanup = undefined
        }
        slot.cleanup = slot.fn()
      }
    }
    export function __cleanupEffects() {
      for (const slot of effectSlots) {
        if (typeof slot.cleanup === 'function') {
          slot.cleanup()
          slot.cleanup = undefined
        }
        slot.mounted = false
      }
    }
    export function createContext(defaultValue) {
      return { defaultValue }
    }
    export function createElement(type, props, ...children) {
      return { type, props, children }
    }
    export function useContext(ctx) {
      return currentContextValues.has(ctx) ? currentContextValues.get(ctx) : ctx.defaultValue
    }
    export function useRef(init) {
      const i = hookIdx++
      if (!(i in hookSlots)) hookSlots[i] = { current: init }
      return hookSlots[i]
    }
    export function useState(init) {
      const i = hookIdx++
      if (!(i in hookSlots)) hookSlots[i] = typeof init === 'function' ? init() : init
      const set = (v) => { hookSlots[i] = typeof v === 'function' ? v(hookSlots[i]) : v }
      return [hookSlots[i], set]
    }
    export function useReducer(reducer, init) {
      const i = hookIdx++
      if (!(i in hookSlots)) hookSlots[i] = init
      const dispatch = (action) => { hookSlots[i] = reducer(hookSlots[i], action) }
      return [hookSlots[i], dispatch]
    }
    export function useCallback(fn) {
      const i = hookIdx++
      hookSlots[i] = fn
      return fn
    }
    function scheduleEffect(fn, deps) {
      const i = hookIdx++
      const prev = hookSlots[i]
      const changed =
        !prev ||
        !prev.mounted ||
        deps === undefined ||
        prev.deps === undefined ||
        deps.length !== prev.deps.length ||
        deps.some((d, k) => !Object.is(d, prev.deps[k]))
      const slot = prev ?? { fn, deps, cleanup: undefined, mounted: false, shouldRun: false }
      slot.fn = fn
      slot.deps = deps
      if (changed) {
        slot.mounted = true
        slot.shouldRun = true
      }
      if (!prev) {
        hookSlots[i] = slot
        effectSlots.push(slot)
      }
    }
    export function useEffect(fn, deps) {
      scheduleEffect(fn, deps)
    }
    export function useLayoutEffect(fn, deps) {
      scheduleEffect(fn, deps)
    }
  `
  const reactStubUrl = `data:text/javascript;base64,${Buffer.from(hooksModSrc).toString('base64')}`
  const reactMod = await import(reactStubUrl)
  const shownUrl = transpileDataUrl('../src/shown.ts', { react: reactStubUrl })
  const shownMod = await import(shownUrl)
  const speechApiStub = `data:text/javascript;base64,${Buffer.from(
    'export function useSpeechConfig() { return { available: true, language: "auto", max_seconds: 120 } }\nexport async function transcribeAudio() { return { text: "ok" } }\n',
  ).toString('base64')}`
  const captureStub = `data:text/javascript;base64,${Buffer.from(
    'export class CaptureError extends Error { constructor(c) { super(c); this.code = c } }\nexport function classifyCaptureError() { return "capture_failed" }\nexport function isSpeechCaptureSupported() { return true }\nlet lastInterrupt = null;\nexport function __triggerInterrupt(frozen) { lastInterrupt?.(frozen) }\nexport function startCapture() { return Promise.resolve({ samples: () => 16000, onLevel: () => {}, onLimitReached: () => {}, onInterrupted: (fn) => { lastInterrupt = fn }, stop: async () => ({ blob: new Blob(["wav"]), durationMs: 2000, isSilent: false }), cancel: () => {} }) }\n',
  ).toString('base64')}`
  const wavUrl = transpileDataUrl('../src/speech/wav.ts')
  const useDictationUrl = transpileDataUrl('../src/speech/useDictation.ts', {
    react: reactStubUrl,
    '../api': apiUrl,
    '../leaveGuard': leaveGuardUrl,
    '../shown': shownUrl,
    './api': speechApiStub,
    './capture': captureStub,
    './logic': speechLogicUrl,
    './wav': wavUrl,
  })
  const captureMod = await import(captureStub)
  const dictMod = await import(useDictationUrl)

  const origSecure = globalThis.window.isSecureContext
  globalThis.window.isSecureContext = true
  try {
    // 18a. Inside KeptView: <Activity mode="hidden"> runs effect cleanups, protection MUST remain active until letGoBox(box).
    reactMod.__resetHooks()
    const box = shownMod.keptBox(false)
    reactMod.__setContext(shownMod.KeptView, box)
    const renderDict = () => {
      reactMod.__beginRender()
      const ctl = dictMod.useDictation({
        target: 'agent',
        enabled: true,
        userId: 1,
        draftKey: 'agents k-hidden',
        draft: '',
        setDraft: () => {},
        fieldRef: { current: null },
      })
      reactMod.__flushEffects()
      return ctl
    }
    let ctl = renderDict()
    // Start recording and freeze it into 'interrupted' state (unsaved audio in memory).
    ctl.toggle()
    await flush()
    captureMod.__triggerInterrupt({ blob: new Blob(['wav']), durationMs: 2500 })
    ctl = renderDict()
    assert.equal(ctl.state.phase, 'interrupted')
    assert.equal(dictMod.hasActiveUnsavedDictation(), true)
    assert.equal(leaveGuard.hasTrackedDrafts(), true)
    assert.equal(leaveGuard.activeReloadBlocker(), 'dictation')

    // Hide the agent tab under <Activity mode="hidden">: hideBox(box, true) then run effect cleanups.
    shownMod.hideBox(box, true)
    reactMod.__cleanupEffects()
    await flush()

    assert.equal(dictMod.hasActiveUnsavedDictation(), false, 'hidden Activity tab must NOT block closing an unrelated visible tab')
    assert.equal(leaveGuard.hasTrackedDrafts(), true, 'hidden Activity tab must keep page-level draft guard')
    assert.equal(leaveGuard.activeReloadBlocker(), 'dictation', 'hidden Activity tab must keep dictation reload blocker')

    // Returning after >= 30 min while tab is hidden MUST NOT auto-reload (prompt only).
    const h = makeHarness({
      hasDrafts: () => leaveGuard.hasTrackedDrafts(),
      activeBlocker: () => leaveGuard.activeReloadBlocker(),
    })
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.3.20')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await flush()
    assert.equal(h.reloadCount, 0, 'hidden tab with interrupted dictation must block auto-reload')
    assert.equal(h.toastCount, 1, 'hidden tab with interrupted dictation must prompt instead')
    assert.equal(h.logs.at(-1)?.action, 'defer-dictation')

    // Re-show tab -> active-tab unsaved dictation check resumes; then hide again and close via letGoBox(box) -> zero leaked guards.
    shownMod.hideBox(box, false)
    renderDict()
    assert.equal(dictMod.hasActiveUnsavedDictation(), true, 're-shown Activity tab must re-register active unsaved dictation check')
    shownMod.hideBox(box, true)
    reactMod.__cleanupEffects()
    assert.equal(dictMod.hasActiveUnsavedDictation(), false, 're-hidden Activity tab clears active unsaved dictation check again')
    assert.equal(leaveGuard.activeReloadBlocker(), 'dictation', 'still protected while hidden after re-hide')
    shownMod.letGoBox(box)
    assert.equal(dictMod.hasActiveUnsavedDictation(), false, 'letGoBox must release unsavedDictationChecks')
    assert.equal(leaveGuard.hasTrackedDrafts(), false, 'letGoBox must release draft check without leak')
    assert.equal(leaveGuard.activeReloadBlocker(), null, 'letGoBox must release reload blocker without leak')

    // 18b. Normal unmount outside KeptView (box = null) -> releases cleanly via microtask.
    reactMod.__resetHooks()
    reactMod.__setContext(shownMod.KeptView, null)
    ctl = renderDict()
    ctl.toggle()
    await flush()
    captureMod.__triggerInterrupt({ blob: new Blob(['wav']), durationMs: 2500 })
    renderDict()
    assert.equal(leaveGuard.activeReloadBlocker(), 'dictation')
    reactMod.__cleanupEffects()
    await flush()
    assert.equal(dictMod.hasActiveUnsavedDictation(), false, 'normal unmount must release unsavedDictationChecks')
    assert.equal(leaveGuard.hasTrackedDrafts(), false, 'normal unmount must release draft check')
    assert.equal(leaveGuard.activeReloadBlocker(), null, 'normal unmount must release reload blocker')
  } finally {
    globalThis.window.isSecureContext = origSecure
  }
}

// 19. P2-1: Return auto-reload window expiry & user interaction revoke auto-reload (prompt only).
{
  // 19a. Hung /api/bootstrap past return window (10s): later VERSION_EVENT and late bootstrap both prompt only, never reload.
  let resolveHung
  const h = makeHarness({
    onFetch: () => new Promise((resolve) => { resolveHung = resolve }),
  })
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(35 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  // User waits 15s (> 10s return window), then another API sees a new version.
  h.advance(15 * 1000)
  h.ctl.onVersion('0.4.0')
  assert.equal(h.reloadCount, 0, 'expired return window must never auto-reload on later VERSION_EVENT')
  assert.equal(h.toastCount, 1, 'expired return window falls back to prompt')
  // Later the hung /api/bootstrap finally resolves with the new version.
  resolveHung('0.4.0')
  await flush()
  assert.equal(h.reloadCount, 0, 'late bootstrap after expiry must never auto-reload')
  assert.equal(h.toastCount, 1, 'must not duplicate already-visible toast')

  // 19b. User interacts (pointerdown / keydown) while /api/bootstrap is still in flight within the 10s window -> no auto-reload, prompt only.
  let resolveInteractive
  const h2 = makeHarness({
    onFetch: () => new Promise((resolve) => { resolveInteractive = resolve }),
  })
  h2.setHidden(true)
  h2.ctl.onVisibilityChange()
  h2.advance(35 * 60 * 1000)
  h2.setHidden(false)
  h2.ctl.onVisibilityChange()
  h2.advance(2 * 1000)
  h2.ctl.onUserInteraction()
  resolveInteractive('0.4.1')
  await flush()
  assert.equal(h2.reloadCount, 0, 'user interaction during return check must revoke auto-reload')
  assert.equal(h2.toastCount, 1, 'user interaction during return check falls back to prompt')
  assert.equal(h2.logs.at(-1)?.action, 'prompt')
}

// 20. P2-2: Version rollback (A -> B -> A) clears stale state/toast & out-of-order check tokens are discarded.
{
  // 20a. Rollback A -> B -> A: stale latestVersion is cleared and stale toast is hidden; >= 30m return does NOT reload.
  const h = makeHarness()
  h.ctl.onVersion('0.3.2')
  assert.equal(h.toastCount, 1)
  assert.equal(h.hideToastCount, 0)

  // Server rolls back to 0.3.1 while page was hidden for 35m.
  h.setNextFetched('0.3.1')
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(35 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await flush()
  assert.equal(h.reloadCount, 0, 'rolled-back server must NOT trigger auto-reload')
  assert.equal(h.hideToastCount, 1, 'rolled-back server must close stale update toast')

  // Subsequent return with 0.3.1 must neither reload nor prompt.
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(5 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await flush()
  assert.equal(h.reloadCount, 0)
  assert.equal(h.toastCount, 1)

  // 20b. Out-of-order foreground checks: slow check #1 (returns '0.3.9') superseded by fast check #2 (returns '0.3.1').
  const resolvers = []
  const h2 = makeHarness({
    onFetch: () => new Promise((resolve) => { resolvers.push(resolve) }),
  })
  // Return #1 (starts check token 1)
  h2.setHidden(true)
  h2.ctl.onVisibilityChange()
  h2.advance(35 * 60 * 1000)
  h2.setHidden(false)
  h2.ctl.onVisibilityChange()
  assert.equal(resolvers.length, 1)
  const firstSignal = h2.fetchSignals[0]

  // Hide & Return #2 before check #1 resolves (aborts check #1 and starts check token 2)
  h2.setHidden(true)
  h2.ctl.onVisibilityChange()
  assert.equal(firstSignal?.aborted, true, 'hiding must abort superseded foreground version check')
  h2.advance(35 * 60 * 1000)
  h2.setHidden(false)
  h2.ctl.onVisibilityChange()
  assert.equal(resolvers.length, 2)

  // Newer check #2 resolves '0.3.1' first
  resolvers[1]('0.3.1')
  await flush()
  // Stale check #1 resolves '0.3.9' later -> must be completely ignored!
  resolvers[0]('0.3.9')
  await flush()
  assert.equal(h2.reloadCount, 0, 'stale check token must never trigger reload')
  assert.equal(h2.toastCount, 0, 'stale check token must never trigger toast')
}

// 21. P2-3: Add Host manual key selection, Edit Host hidden credentialId after switching back, and bound generated key.
{
  // Add Host: clean with initialCredentialId = null, dirty as soon as user manually picks or imports key #9.
  const addClean = {
    editing: false,
    loaded: true,
    savedConn: null,
    initialCredentialId: null,
    name: '',
    address: '',
    port: '22',
    username: '',
    auth: 'key',
    credentialId: null,
    jumpId: null,
    tmuxSocket: '',
    password: '',
    generatedKeyIds: [],
  }
  assert.equal(pageText.hasUnsavedHostFormChanges(addClean), false)
  const addManualKey = { ...addClean, credentialId: 9 }
  assert.equal(pageText.hasUnsavedHostFormChanges(addManualKey), true, 'manually selected/imported key marks Add Host dirty')

  // Verify dirty manual key blocks auto-reload (prompt only).
  const offAdd = leaveGuard.registerDraftCheck(() => pageText.hasUnsavedHostFormChanges(addManualKey), { alwaysConfirm: true })
  try {
    const h = makeHarness({
      hasDrafts: () => leaveGuard.hasTrackedDrafts(),
      activeBlocker: () => leaveGuard.activeReloadBlocker(),
    })
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.4.2')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await flush()
    assert.equal(h.reloadCount, 0, 'Add Host with manually chosen key must block auto-reload')
    assert.equal(h.toastCount, 1, 'Add Host with manually chosen key must prompt instead')
    assert.equal(h.logs.at(-1)?.action, 'defer-draft')
  } finally {
    offAdd()
  }

  // Edit Host (password auth): switching to key -> picking key 5 -> switching back to password must NOT be dirty.
  const savedPassConn = {
    address: '10.0.0.21',
    port: '22',
    username: 'operator',
    auth: 'password',
    credentialId: null,
    jumpId: null,
    tmuxSocket: '',
  }
  assert.equal(
    pageText.hasUnsavedHostConnectionChanges(savedPassConn, { ...savedPassConn, credentialId: 5, password: '' }),
    false,
    'hidden credentialId on non-key host must not mark connection dirty',
  )
  assert.equal(
    pageText.hasUnsavedHostFormChanges({
      editing: true,
      loaded: true,
      savedName: 'gamma-node',
      savedConn: savedPassConn,
      name: 'gamma-node',
      ...savedPassConn,
      credentialId: 5,
      password: '',
      generatedKeyIds: [],
    }),
    false,
    'switching non-key host to key and back must not falsely report unsaved edits',
  )

  // Edit Host: generated key that was already bound to the saved host must NOT falsely report unsaved edits.
  const savedBoundKeyConn = {
    address: '10.0.0.22',
    port: '22',
    username: 'operator',
    auth: 'key',
    credentialId: 11,
    jumpId: null,
    tmuxSocket: '',
  }
  assert.equal(
    pageText.hasUnsavedHostFormChanges({
      editing: true,
      loaded: true,
      savedName: 'delta-node',
      savedConn: savedBoundKeyConn,
      name: 'delta-node',
      ...savedBoundKeyConn,
      password: '',
      generatedKeyIds: [11],
    }),
    false,
    'generated key already bound to saved host must not report unsaved edits',
  )
  assert.equal(
    pageText.hasUnsavedHostFormChanges({
      editing: true,
      loaded: true,
      savedName: 'delta-node',
      savedConn: savedBoundKeyConn,
      name: 'delta-node',
      ...savedBoundKeyConn,
      password: '',
      generatedKeyIds: [10, 11],
    }),
    true,
    'another unbound generated key must still report unsaved edits',
  )
}

// 22. P2-4: Admin exports (beginActiveDownload) & Settings avatar upload (beginActiveUpload) block auto-reload (prompt only).
{
  const endDl = saveFileMod.beginActiveDownload()
  try {
    assert.equal(saveFileMod.hasActiveDownloads(), true)
    const h = makeHarness({
      activeBlocker: () => leaveGuard.activeReloadBlocker() ?? (apiMod.hasActiveUploads() || saveFileMod.hasActiveDownloads() ? 'transfer' : null),
    })
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.4.3')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await flush()
    assert.equal(h.reloadCount, 0, 'in-flight admin export download must block auto-reload')
    assert.equal(h.toastCount, 1, 'in-flight admin export download must prompt instead')
    assert.equal(h.logs.at(-1)?.action, 'defer-transfer')
  } finally {
    endDl()
    endDl() // idempotent release
  }
  assert.equal(saveFileMod.hasActiveDownloads(), false)

  const endUp = apiMod.beginActiveUpload()
  try {
    assert.equal(apiMod.hasActiveUploads(), true)
    const h = makeHarness({
      activeBlocker: () => leaveGuard.activeReloadBlocker() ?? (apiMod.hasActiveUploads() || saveFileMod.hasActiveDownloads() ? 'transfer' : null),
    })
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.4.4')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await flush()
    assert.equal(h.reloadCount, 0, 'in-flight avatar upload must block auto-reload')
    assert.equal(h.toastCount, 1, 'in-flight avatar upload must prompt instead')
    assert.equal(h.logs.at(-1)?.action, 'defer-transfer')
  } finally {
    endUp()
    endUp() // idempotent release
  }
  assert.equal(apiMod.hasActiveUploads(), false)

  const adminSrc = readSrc('../src/pages/Admin.tsx')
  assert.equal((adminSrc.match(/beginActiveDownload\(\)/g) ?? []).length, 3, 'Admin.tsx must wrap all 3 export endpoints with beginActiveDownload()')
  const settingsSrc = readSrc('../src/pages/Settings.tsx')
  assert.match(settingsSrc, /beginActiveUpload\(\)/, 'Settings.tsx must wrap avatar upload with beginActiveUpload()')
}

// 23. P3: Confirming manual reload does not re-pop update toast on dialog onClose(); wiring checks for ariaLabel & SSO allowLeave.
{
  const h = makeHarness()
  h.ctl.onVersion('0.4.5')
  assert.equal(h.toastCount, 1)
  h.ctl.onToastDismiss()
  // User clicks Reload -> Confirm opens -> user clicks Confirm -> onManualReload() then Confirm calls onClose() -> onReloadConfirmCancel()
  h.ctl.onManualReload()
  h.ctl.onReloadConfirmCancel()
  assert.equal(h.toastCount, 1, 'confirming reload must NOT re-pop update toast on dialog close')
  assert.equal(h.logs.at(-1)?.action, 'manual-reload')

  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
  assert.match(newAgentSrc, /ariaLabel:\s*parts\.fullText/, 'History Import-into items must expose ariaLabel with mux kind')
  const uiSrc = readSrc('../src/components/ui.tsx')
  assert.match(uiSrc, /aria-label=\{item\.ariaLabel\}/, 'MenuEntry must pass ariaLabel to button/link')
  const authSrc = readSrc('../src/pages/Auth.tsx')
  assert.match(authSrc, /href=\{'\/api\/auth\/oidc\/start\?next='[\s\S]*?isPlainPrimaryClick\(e\)\)\s*allowLeave\(\)/, 'LoginPage SSO link must only call allowLeave() on plain primary click')
  const appSrc = readSrc('../src/app.tsx')
  assert.match(appSrc, /addEventListener\('pointerdown',\s*onInteract/, 'app.tsx listens for pointerdown interaction')
  assert.match(appSrc, /addEventListener\('keydown',\s*onInteract/, 'app.tsx listens for keydown interaction')
  assert.match(appSrc, /addEventListener\('wheel',\s*onInteract/, 'app.tsx listens for wheel interaction')
  assert.match(appSrc, /removeEventListener\('wheel',\s*onInteract/, 'app.tsx removes wheel listener on cleanup')
  assert.match(appSrc, /syncGatewayVersion/, 'app.tsx syncs gateway version after /api/bootstrap check')
  assert.match(appSrc, /hideToast:\s*hideUpdateToast/, 'app.tsx wires hideToast for version rollback')
  assert.match(appSrc, /confirmedReloadRef/, 'app.tsx avoids re-popping toast after Confirm reload')
}

// --- Round 4 final polish regression tests ---

// 24. Round 4 #1: wheel interaction during >= 30m return check revokes auto-reload (prompt only).
{
  let resolveWheelCheck
  const h = makeHarness({
    onFetch: () => new Promise((resolve) => { resolveWheelCheck = resolve }),
  })
  const onWheel = () => h.ctl.onUserInteraction()
  globalThis.window.addEventListener('wheel', onWheel, { capture: true, passive: true })
  try {
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    h.advance(1500)
    globalThis.window.dispatchEvent(new Event('wheel'))
    resolveWheelCheck('0.5.0')
    await flush()
    assert.equal(h.reloadCount, 0, 'wheel interaction during return check must revoke auto-reload')
    assert.equal(h.toastCount, 1, 'wheel interaction during return check falls back to prompt')
  } finally {
    globalThis.window.removeEventListener('wheel', onWheel, true)
  }
}

// 25. Round 4 #2: A -> B -> A (via /api/bootstrap syncGatewayVersion) -> B re-deploy prompts again;
//     passive A rollback during in-flight check clears stale state and prevents late B from auto-reloading.
{
  // 25a. API dedup reset via syncGatewayVersion on A -> B -> A -> B.
  assert.equal(typeof apiMod.syncGatewayVersion, 'function', 'api.ts must export syncGatewayVersion')
  const origFetch = globalThis.fetch
  const h = makeHarness({ loaded: '0.5.0' })
  const onVer = (e) => h.ctl.onVersion(e.detail)
  globalThis.window.addEventListener(apiMod.VERSION_EVENT, onVer)
  try {
    // Deploy B (0.5.1): normal API response header triggers VERSION_EVENT -> prompt #1.
    globalThis.fetch = async () => new Response(JSON.stringify({ ok: true }), { status: 200, headers: { 'X-Corral-Version': '0.5.1' } })
    await apiMod.api('GET', '/api/sessions')
    assert.equal(h.toastCount, 1, 'first deploy B must prompt')

    // Rollback to A (0.5.0): /api/bootstrap JSON confirms 0.5.0 (even without X-Corral-Version header) -> syncGatewayVersion('0.5.0').
    h.setHidden(true)
    h.ctl.onVisibilityChange()
    h.advance(35 * 60 * 1000)
    h.setNextFetched('0.5.0')
    h.setHidden(false)
    h.ctl.onVisibilityChange()
    await flush()
    apiMod.syncGatewayVersion('0.5.0')
    assert.equal(h.reloadCount, 0, 'rollback to A must not reload')
    assert.equal(h.hideToastCount, 1, 'rollback to A must hide stale toast')

    // Re-deploy B (0.5.1): normal API response header must NOT be swallowed by API dedup -> prompt #2!
    globalThis.fetch = async () => new Response(JSON.stringify({ ok: true }), { status: 200, headers: { 'X-Corral-Version': '0.5.1' } })
    await apiMod.api('GET', '/api/sessions')
    assert.equal(h.toastCount, 2, 're-deploying B after A->B->A rollback must prompt again')
  } finally {
    globalThis.window.removeEventListener(apiMod.VERSION_EVENT, onVer)
    globalThis.fetch = origFetch
  }

  // 25b. Passive rollback event (v === loaded) arriving while foreground check is in flight.
  let resolveStaleCheck
  const h2 = makeHarness({
    loaded: '0.5.0',
    onFetch: () => new Promise((resolve) => { resolveStaleCheck = resolve }),
  })
  h2.ctl.onVersion('0.5.1')
  assert.equal(h2.toastCount, 1)
  h2.setHidden(true)
  h2.ctl.onVisibilityChange()
  h2.advance(35 * 60 * 1000)
  h2.setHidden(false)
  h2.ctl.onVisibilityChange()
  // Server rolls back to 0.5.0 and another API response delivers passive VERSION_EVENT('0.5.0') mid-check.
  h2.ctl.onVersion('0.5.0')
  assert.equal(h2.hideToastCount, 1, 'passive rollback during in-flight check must immediately hide stale toast')
  // Late /api/bootstrap response from before rollback arrives with '0.5.1' -> must NOT reload or re-prompt!
  resolveStaleCheck('0.5.1')
  await flush()
  assert.equal(h2.reloadCount, 0, 'late check returning B after passive A rollback must NOT auto-reload')
  assert.equal(h2.toastCount, 1, 'late check returning B after passive A rollback must NOT re-prompt')
}

// 26. Round 4 #3: Dismissing visible B toast while a foreground return check is in flight does not immediately re-pop B.
{
  let resolveCheck
  const h = makeHarness({
    loaded: '0.6.0',
    onFetch: () => new Promise((resolve) => { resolveCheck = resolve }),
  })
  h.ctl.onVersion('0.6.1')
  assert.equal(h.toastCount, 1)

  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(5 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  // User manually dismisses the visible toast while the return check is still in flight.
  h.ctl.onToastDismiss()
  // Same check resolves with '0.6.1' -> must respect dismissal and NOT immediately re-pop!
  resolveCheck('0.6.1')
  await flush()
  assert.equal(h.toastCount, 1, 'dismissing toast during in-flight check must not immediately re-pop for same version')
  assert.equal(h.reloadCount, 0)

  // Next hide + return foreground check DOES re-prompt as expected.
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(5 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  resolveCheck('0.6.1')
  await flush()
  assert.equal(h.toastCount, 2, 'subsequent return to foreground re-prompts after earlier dismissal')
}

// 27. Round 4 #5: LoginPage SSO link calls allowLeave() only on plain primary click (not Ctrl/Cmd+click).
{
  const linkPolicyMod = await loadTs('../src/linkPolicy.ts')
  let bypassCount = 0
  const handleSsoClick = (e) => {
    if (linkPolicyMod.isPlainPrimaryClick(e)) bypassCount++
  }
  handleSsoClick({ button: 0, ctrlKey: true, metaKey: false, shiftKey: false, altKey: false })
  handleSsoClick({ button: 0, ctrlKey: false, metaKey: true, shiftKey: false, altKey: false })
  handleSsoClick({ button: 1, ctrlKey: false, metaKey: false, shiftKey: false, altKey: false })
  assert.equal(bypassCount, 0, 'Ctrl/Cmd/middle click on SSO link must NOT bypass leave guard')
  handleSsoClick({ button: 0, ctrlKey: false, metaKey: false, shiftKey: false, altKey: false })
  assert.equal(bypassCount, 1, 'plain primary click on SSO link must bypass leave guard')
}

// 28. Online recovery check after offline wake failure: prompts without auto-reload, respects dismissal & in-flight checks.
{
  // 28a. Wake check after >= 30m fails while offline -> onOnline() succeeds with new version -> prompts (no auto-reload).
  let shouldFail = true
  const h = makeHarness({
    loaded: '0.6.0',
    onFetch: async () => {
      if (shouldFail) throw new Error('offline')
      return '0.7.0'
    },
  })
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(35 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  await flush()
  assert.equal(h.fetchCount, 1)
  assert.equal(h.toastCount, 0, 'offline wake failure leaves toast unshown')
  assert.equal(h.reloadCount, 0)

  // Network returns -> onOnline() runs prompt-only check -> shows update toast without auto-reloading.
  shouldFail = false
  h.ctl.onOnline()
  await flush()
  assert.equal(h.fetchCount, 2)
  assert.equal(h.toastCount, 1, 'onOnline recovery check must show update toast')
  assert.equal(h.reloadCount, 0, 'onOnline recovery check must never surprise auto-reload')
  assert.deepEqual(h.logs.at(-1), { action: 'prompt', from: '0.6.0', to: '0.7.0' })

  // 28b. User dismisses toast while staying visible -> subsequent onOnline() for same version does NOT spam-reprompt.
  h.ctl.onToastDismiss()
  h.ctl.onOnline()
  await flush()
  assert.equal(h.fetchCount, 3)
  assert.equal(h.toastCount, 1, 'onOnline must not spam-reprompt a toast dismissed while staying visible')
  assert.equal(h.reloadCount, 0)

  // Hidden tab ignores onOnline() completely (no fetch).
  h.setHidden(true)
  h.ctl.onOnline()
  await flush()
  assert.equal(h.fetchCount, 3, 'hidden tab must not run onOnline fetch')

  // 28c. In-flight check is not duplicated by onOnline(), and rollback on online clears stale state.
  let resolveInFlight
  const h2 = makeHarness({
    loaded: '0.6.0',
    onFetch: () => new Promise((resolve) => { resolveInFlight = resolve }),
  })
  h2.ctl.onVersion('0.7.0')
  assert.equal(h2.toastCount, 1)
  h2.ctl.onOnline()
  assert.equal(h2.fetchCount, 1)
  h2.ctl.onOnline()
  assert.equal(h2.fetchCount, 1, 'onOnline must not start a duplicate check while one is in flight')
  resolveInFlight('0.6.0')
  await flush()
  assert.equal(h2.hideToastCount, 1, 'onOnline returning loaded version clears stale update toast')

  // 28d. Wiring check in app.tsx: online event listener added and cleaned up.
  const appSrc = readSrc('../src/app.tsx')
  assert.match(appSrc, /window\.addEventListener\('online',\s*onOnline\)/, 'app.tsx must listen for online event in UpdateNotice')
  assert.match(appSrc, /window\.removeEventListener\('online',\s*onOnline\)/, 'app.tsx must remove online event listener on cleanup')
}

console.log('update-notice: all tests passed')
