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
globalThis.document ??= { documentElement: { lang: 'en' } }
const winTarget = new EventTarget()
globalThis.window ??= Object.assign(winTarget, {
  matchMedia: () => ({ matches: false }),
  location: { protocol: 'http:', host: '127.0.0.1:8080', origin: 'http://127.0.0.1:8080' },
  setTimeout,
  clearTimeout,
})
globalThis.location ??= globalThis.window.location

const i18nUrl = transpileDataUrl('../src/i18n.ts')
const apiUrl = transpileDataUrl('../src/api.ts', { './i18n': i18nUrl })
const saveFileUrl = transpileDataUrl('../src/saveFile.ts')
const leaveGuardUrl = transpileDataUrl('../src/leaveGuard.ts')
const sendTextUrl = transpileDataUrl('../src/terminal/sendText.ts')
const speechLogicUrl = transpileDataUrl('../src/speech/logic.ts', { '../terminal/sendText': sendTextUrl })
const pageTextUrl = transpileDataUrl('../src/pages/pageText.ts', { '../i18n': i18nUrl, '../api': apiUrl })

const { AUTO_RELOAD_HIDDEN_MS, createUpdateNoticeController } = await loadTs('../src/updateNotice.ts')
const leaveGuard = await import(leaveGuardUrl)
const apiMod = await import(apiUrl)
const saveFileMod = await import(saveFileUrl)
const speechLogic = await import(speechLogicUrl)
const pageText = await import(pageTextUrl)

assert.equal(AUTO_RELOAD_HIDDEN_MS, 30 * 60 * 1000)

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
  let reloadCount = 0
  let fetchCount = 0
  const logs = []

  const ctl = createUpdateNoticeController({
    loaded: overrides.loaded ?? '0.3.1',
    now: () => now,
    isHidden: () => hidden,
    hasDrafts: overrides.hasDrafts ?? (() => drafts),
    hasOpenDialog: overrides.hasOpenDialog ?? (() => dialog),
    activeBlocker: overrides.activeBlocker ?? (() => blocker),
    isReloadConfirmOpen: () => confirmOpen,
    fetchVersion: async () => {
      fetchCount++
      if (overrides.onFetch) return overrides.onFetch()
      return nextFetched
    },
    showToast: () => {
      toastCount++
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
    advance: (ms) => { now += ms },
    setHidden: (v) => { hidden = v },
    setDrafts: (v) => { drafts = v },
    setDialog: (v) => { dialog = v },
    setBlocker: (v) => { blocker = v },
    setConfirmOpen: (v) => { confirmOpen = v },
    setNextFetched: (v) => { nextFetched = v },
    get toastCount() { return toastCount },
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

  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(5 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  assert.equal(h.toastCount, 2)
  assert.equal(h.reloadCount, 0)
  assert.deepEqual(h.logs[1], {
    action: 'reprompt',
    from: '0.3.1',
    to: '0.3.2',
    hiddenMs: 5 * 60 * 1000,
  })
}

// 2. Boundary: 29m59s in background does NOT auto-reload; 30m00s DOES auto-reload.
{
  const h = makeHarness()
  h.ctl.onVersion('0.3.2')
  h.ctl.onToastDismiss()

  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(AUTO_RELOAD_HIDDEN_MS - 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  assert.equal(h.reloadCount, 0, '29m59s must not auto-reload')
  assert.equal(h.toastCount, 2, '29m59s re-prompts instead')

  h.ctl.onToastDismiss()
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(AUTO_RELOAD_HIDDEN_MS)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  assert.equal(h.reloadCount, 1, '30m00s with no draft/dialog/blocker must auto-reload')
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
  h.ctl.onVersion('0.3.5')
  h.ctl.onToastDismiss()
  h.setDialog(true)
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(45 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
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
  h.ctl.onVersion('0.3.6')
  assert.equal(h.toastCount, 1)

  h.setDrafts(true)
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(31 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  assert.equal(h.reloadCount, 0)
  assert.equal(h.toastCount, 1, 'must not duplicate already-visible toast when deferred')

  h.setDrafts(false)
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.advance(31 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
  assert.equal(h.reloadCount, 1, 'auto-reloads once draft is cleared and returned after >=30m')
}

// 8. VERSION_EVENT arriving while hidden does not prompt until visible.
{
  const h = makeHarness()
  h.setHidden(true)
  h.ctl.onVisibilityChange()
  h.ctl.onVersion('0.3.7')
  assert.equal(h.toastCount, 0, 'must not show toast while hidden')
  h.advance(2 * 60 * 1000)
  h.setHidden(false)
  h.ctl.onVisibilityChange()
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
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(h.reloadCount, 1, 'must auto-reload exactly once even when VERSION_EVENT fires during bootstrap')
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
    name: '',
    address: '',
    port: '22',
    username: '',
    auth: 'key',
    credentialId: 7, // auto-selected default key must NOT count as dirty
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

console.log('update-notice: all tests passed')
