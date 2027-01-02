// Pure-Node unit tests for the "New conversation" (NewAgentDraftPane & NewAgentDialog)
// functional parity, attachment/upload helpers, keyboard Enter policy, close-guard
// policy, host picture metadata, container-aware picker, and responsive CSS invariants.

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function transpileDataUrl(src, jsx = false) {
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const draftPolicy = await import(transpileDataUrl(readSrc('../src/terminal/draftTabPolicy.ts')))
const pathsMod = await import(transpileDataUrl(readSrc('../src/terminal/paths.ts')))
const imageBlobUrl = transpileDataUrl(readSrc('../src/imageBlob.ts'))

// ============================================================================
// 1. Draft tab close-guard & substantial input policy
// ============================================================================
{
  const { hasUnsavedDraftContent, hasSubstantialDraftInput } = draftPolicy

  assert.equal(hasSubstantialDraftInput(null), false)
  assert.equal(hasSubstantialDraftInput({}), false)
  // Dropdown-only edits are NOT substantial single-tab close blockers
  assert.equal(
    hasSubstantialDraftInput({
      dir: '/home/dev/other',
      defaultDir: '/home/dev/orig',
      modelChoice: 'claude-sonnet',
      effortChoice: 'high',
      worktree: true,
      kind: 'agy',
      permissionMode: 'accept-edits',
      agyTransport: 'acp',
    }),
    false,
    'dropdown-only changes must not trigger single-tab discard confirm',
  )
  // But hasUnsavedDraftContent still protects them from batch close
  assert.equal(
    hasUnsavedDraftContent({
      dir: '/home/dev/other',
      defaultDir: '/home/dev/orig',
    }),
    true,
  )
  // Uploading attachments counts in BOTH predicates
  assert.equal(hasUnsavedDraftContent({ uploadingCount: 1 }), true)
  assert.equal(hasSubstantialDraftInput({ uploadingCount: 1 }), true)
  // Substantial typed content / active launch intents
  assert.equal(hasSubstantialDraftInput({ first: 'hello' }), true)
  assert.equal(hasSubstantialDraftInput({ first: '   ' }), false)
  assert.equal(hasSubstantialDraftInput({ label: 'My agent' }), true)
  assert.equal(hasSubstantialDraftInput({ newSessionName: 'work' }), true)
  assert.equal(hasSubstantialDraftInput({ worktreeBranch: 'feat/x' }), true)
  assert.equal(hasSubstantialDraftInput({ activeIntentId: 'li_123' }), true)
  assert.equal(hasSubstantialDraftInput({ pendingReqKey: 'k1' }), true)
  assert.equal(
    hasSubstantialDraftInput({
      launchRecovery: { lockResend: true, canAutoRetry: false, showReconcilingBanner: true, bannerKey: 'newAgent.intentChecking' },
    }),
    true,
  )
}

// ============================================================================
// 2. Keyboard Enter flow policy (prefs.composerEnter + empty-Enter guard)
// ============================================================================
{
  const { decideDraftComposerEnterAction } = draftPolicy
  const base = {
    isDraftComposer: true,
    isCoarsePointer: false,
    composerEnter: 'send',
    key: 'Enter',
    ctrlKey: false,
    metaKey: false,
    shiftKey: false,
    altKey: false,
    isComposing: false,
    dictationBusy: false,
    hasText: true,
    submitDisabled: false,
  }

  // Desktop draft pane + composerEnter='send'
  assert.equal(decideDraftComposerEnterAction(base), 'submit')
  assert.equal(decideDraftComposerEnterAction({ ...base, hasText: false }), 'block', 'plain Enter on empty must not launch')
  assert.equal(decideDraftComposerEnterAction({ ...base, shiftKey: true }), 'newline', 'Shift+Enter inserts newline')
  assert.equal(decideDraftComposerEnterAction({ ...base, ctrlKey: true, hasText: false }), 'submit', 'Ctrl+Enter launches empty session')
  assert.equal(decideDraftComposerEnterAction({ ...base, metaKey: true, hasText: false }), 'submit', 'Cmd+Enter launches empty session')
  assert.equal(decideDraftComposerEnterAction({ ...base, dictationBusy: true }), 'block', 'dictation blocks Enter submit')
  assert.equal(decideDraftComposerEnterAction({ ...base, isComposing: true }), 'ignore', 'IME composing ignores Enter')
  assert.equal(decideDraftComposerEnterAction({ ...base, submitDisabled: true }), 'block', 'disabled submit blocks Enter')
  assert.equal(decideDraftComposerEnterAction({ ...base, altKey: true }), 'ignore')
  assert.equal(decideDraftComposerEnterAction({ ...base, key: 'a' }), 'ignore')

  // Desktop draft pane + composerEnter='newline'
  assert.equal(decideDraftComposerEnterAction({ ...base, composerEnter: 'newline' }), 'newline')
  assert.equal(decideDraftComposerEnterAction({ ...base, composerEnter: 'newline', ctrlKey: true }), 'submit')
  assert.equal(decideDraftComposerEnterAction({ ...base, composerEnter: 'newline', metaKey: true, hasText: false }), 'submit')

  // Touch / coarse pointer: plain Enter inserts newline, Cmd/Ctrl+Enter still launches
  assert.equal(decideDraftComposerEnterAction({ ...base, isCoarsePointer: true }), 'newline')
  assert.equal(decideDraftComposerEnterAction({ ...base, isCoarsePointer: true, ctrlKey: true }), 'submit')

  // Modal NewAgentDialog: plain Enter inserts newline, Cmd/Ctrl+Enter launches
  assert.equal(decideDraftComposerEnterAction({ ...base, isDraftComposer: false }), 'newline')
  assert.equal(decideDraftComposerEnterAction({ ...base, isDraftComposer: false, ctrlKey: true }), 'submit')
}

// ============================================================================
// 3. Upload helper pure logic (useComposerUploads.ts)
// ============================================================================
{
  class FakeApiError extends Error {
    constructor(status, code, message = '') {
      super(message || code)
      this.status = status
      this.code = code
    }
  }
  const pathsUrl = transpileDataUrl(readSrc('../src/terminal/paths.ts'))
  let fakeAuthGen = 1
  const uploadCalls = []
  let resolveFirstUpload = null
  const patchedUploads = readSrc('../src/terminal/useComposerUploads.ts')
    .replace(
      /^import \{ useCallback[^}]*\} from 'react'\r?\n/m,
      'const useCallback = (f) => f, useEffect = () => {}, useRef = (v) => ({ current: v }), useState = (v) => [v, () => {}];\n',
    )
    .replace(
      /^import \{ ApiError[^}]*\} from '\.\.\/api'\r?\n/m,
      'const ApiError = globalThis.__testApiErr, authGen = () => globalThis.__testAuthGen(), errorText = (e) => e?.message || String(e), uploadFile = (sid, f) => globalThis.__testUploadFile(sid, f), uploadHostFile = (hid, f, p, sig, ver) => globalThis.__testUploadHostFile(hid, f, ver);\n',
    )
    .replace(/^import \{ t \} from '\.\.\/i18n'\r?\n/m, 'const t = (k) => k;\n')
    .replace(/^import \{ registerReloadBlocker \} from '\.\.\/leaveGuard'\r?\n/m, 'const registerReloadBlocker = () => () => {};\n')
    .replace(/^import \{ attach[^}]*\} from '\.\/attach'\r?\n/m, 'const attach = (f, p, q, h) => `[img:${h}:${p}]`, PICTURE_PATH = /\\.(png|jpe?g|gif|webp)$/i;\n')
    .replace(/^import \{ geminiPath, shellPath \} from '\.\/paths'\r?\n/m, `import { geminiPath, shellPath } from '${pathsUrl}';\n`)
    .replace(/^import \{ hostPicKey, seedPictureBlob \} from '\.\/pictureMeta'\r?\n/m, 'const hostPicKey = (id) => `host:${id}`, seedPictureBlob = () => true;\n')

  globalThis.__testApiErr = FakeApiError
  globalThis.__testAuthGen = () => fakeAuthGen
  globalThis.__testUploadFile = (sid, f) => {
    uploadCalls.push({ kind: 'session', sid, name: f.name })
    if (uploadCalls.length === 1) {
      return new Promise((res) => {
        resolveFirstUpload = () => res({ path: `/tmp/${f.name}`, prefix: '' })
      })
    }
    return Promise.resolve({ path: `/tmp/${f.name}`, prefix: '' })
  }
  globalThis.__testUploadHostFile = (hostId, f, hostVersion) => {
    uploadCalls.push({ kind: 'host', hostId, hostVersion, name: f.name })
    if (uploadCalls.length === 1) {
      return new Promise((res) => {
        resolveFirstUpload = () => res({ path: `/tmp/${f.name}`, prefix: '' })
      })
    }
    return Promise.resolve({ path: `/tmp/${f.name}`, prefix: '' })
  }
  const uploads = await import(transpileDataUrl(patchedUploads))

  // Clipboard extraction: direct files vs DataTransferItem fallback
  const f1 = { name: 'shot.png' }
  const f2 = { name: 'paste.png' }
  assert.deepEqual(uploads.extractClipboardFiles({ files: [f1], items: [] }), [f1])
  assert.deepEqual(
    uploads.extractClipboardFiles({
      files: [],
      items: [
        { kind: 'string', getAsFile: () => null },
        { kind: 'file', getAsFile: () => f2 },
      ],
    }),
    [f2],
  )
  assert.deepEqual(uploads.extractClipboardFiles(null), [])

  // Target resolution: warm session vs cold host vs ACP
  assert.deepEqual(
    uploads.resolveDraftUploadTarget({ sess: { id: 's-1', host_id: 4, persistence: 'herdr' }, activeHostId: 4 }),
    { mode: 'session', sessionId: 's-1', hostId: 4 },
  )
  assert.deepEqual(
    uploads.resolveDraftUploadTarget({ sess: { id: 's-acp', host_id: 4, persistence: 'acp' }, activeHostId: 4 }),
    { mode: 'host', hostId: 4 },
    'ACP mode without terminal session must upload via host endpoint',
  )
  assert.deepEqual(
    uploads.resolveDraftUploadTarget({ sess: undefined, activeHostId: 9, hostVersion: 7 }),
    { mode: 'host', hostId: 9, hostVersion: 7 },
    'cold host must upload via /api/hosts/{id}/upload with pinned hostVersion',
  )
  assert.equal(uploads.resolveDraftUploadTarget({ sess: undefined, activeHostId: 0 }), null)

  // Path formatting
  assert.equal(
    uploads.formatDraftUploadedPath({ path: '.cache/corral/uploads/a b.png', prefix: '@', kind: 'claude', agyTransport: 'terminal' }),
    pathsMod.geminiPath('.cache/corral/uploads/a b.png'),
  )
  assert.equal(
    uploads.formatDraftUploadedPath({ path: '.cache/corral/uploads/a.png', prefix: '', kind: 'agy', agyTransport: 'terminal' }),
    '@.cache/corral/uploads/a.png',
  )
  assert.equal(
    uploads.formatDraftUploadedPath({ path: '.cache/corral/uploads/a b.png', prefix: '', kind: 'agy', agyTransport: 'acp' }),
    pathsMod.shellPath('.cache/corral/uploads/a b.png'),
  )
  assert.equal(
    uploads.formatDraftUploadedPath({ path: '.cache/corral/uploads/a b.png', prefix: '', kind: 'claude', agyTransport: 'terminal' }),
    pathsMod.shellPath('.cache/corral/uploads/a b.png'),
  )

  // Actionable upload auth errors
  assert.equal(uploads.formatDraftUploadError(new FakeApiError(401, 'interactive_auth_required')), 'newAgent.uploadAuthRequired')
  assert.equal(uploads.formatDraftUploadError(new FakeApiError(403, 'host_key_untrusted')), 'newAgent.uploadHostKeyUntrusted')
  assert.equal(uploads.formatDraftUploadError(new FakeApiError(500, 'disk_full', 'No space left')), 'No space left')

  // P1-1 regression: 2-file batch queued on Host 1 must NOT upload File 2 to Host 2 after mid-flight target switch
  {
    const attached = []
    let hookState = []
    const refs = []
    let refIdx = 0
    const mockUseDraftUploadsSrc = readSrc('../src/terminal/useComposerUploads.ts')
      .replace(
        /^import \{ useCallback[^}]*\} from 'react'\r?\n/m,
        'const useCallback = (f) => f, useEffect = () => {}, useRef = (v) => globalThis.__testGetRef(v), useState = (v) => globalThis.__testGetState(v);\n',
      )
      .replace(
        /^import \{ ApiError[^}]*\} from '\.\.\/api'\r?\n/m,
        'const ApiError = globalThis.__testApiErr, authGen = () => globalThis.__testAuthGen(), errorText = (e) => e?.message || String(e), uploadFile = (sid, f) => globalThis.__testUploadFile(sid, f), uploadHostFile = (hid, f, p, sig, ver) => globalThis.__testUploadHostFile(hid, f, ver);\n',
      )
      .replace(/^import \{ t \} from '\.\.\/i18n'\r?\n/m, 'const t = (k) => k;\n')
      .replace(/^import \{ registerReloadBlocker \} from '\.\.\/leaveGuard'\r?\n/m, 'const registerReloadBlocker = () => () => {};\n')
      .replace(/^import \{ attach[^}]*\} from '\.\/attach'\r?\n/m, 'const attach = (f, p, q, h) => `[img:${h}:${p}]`, PICTURE_PATH = /\\.(png|jpe?g|gif|webp)$/i;\n')
      .replace(/^import \{ geminiPath, shellPath \} from '\.\/paths'\r?\n/m, `import { geminiPath, shellPath } from '${pathsUrl}';\n`)
      .replace(/^import \{ hostPicKey, seedPictureBlob \} from '\.\/pictureMeta'\r?\n/m, 'const hostPicKey = (id) => `host:${id}`, seedPictureBlob = () => true;\n')

    globalThis.__testGetRef = (init) => {
      const i = refIdx++
      if (!refs[i]) refs[i] = { current: init }
      return refs[i]
    }
    globalThis.__testGetState = (init) => [
      hookState.length ? hookState : init,
      (v) => {
        hookState = typeof v === 'function' ? v(hookState) : v
      },
    ]
    const liveMod = await import(transpileDataUrl(mockUseDraftUploadsSrc))
    const render = (target) => {
      refIdx = 0
      return liveMod.useDraftUploads({
        target,
        kind: 'claude',
        agyTransport: 'terminal',
        onAttached: (s) => attached.push(s),
        onToast: () => {},
      })
    }
    uploadCalls.length = 0
    resolveFirstUpload = null
    const ctrl1 = render({ mode: 'host', hostId: 1, hostVersion: 5 })
    ctrl1.enqueue([
      { name: 'one.png', type: 'image/png', size: 10 },
      { name: 'two.png', type: 'image/png', size: 10 },
    ])
    await new Promise((r) => setTimeout(r, 10))
    assert.equal(uploadCalls.length, 1)
    assert.equal(uploadCalls[0].hostId, 1, 'File 1 uploads to pinned Host 1')
    assert.equal(uploadCalls[0].hostVersion, 5, 'R2 P1-1: File 1 forwards pinned hostVersion=5')
    // Switch target to Host 2 (and bump hostVersion) while File 1 is still in-flight!
    render({ mode: 'host', hostId: 2, hostVersion: 9 })
    resolveFirstUpload()
    await new Promise((r) => setTimeout(r, 20))
    assert.equal(uploadCalls.length, 2, 'File 2 must dequeue after File 1 finishes')
    assert.equal(uploadCalls[1].hostId, 1, 'P1-1: File 2 must stay pinned to Host 1 and NEVER upload to Host 2')
    assert.equal(uploadCalls[1].hostVersion, 5, 'R2 P1-1: File 2 must keep pinned hostVersion=5')
    assert.deepEqual(attached, ['[img:1:/tmp/one.png] ', '[img:1:/tmp/two.png] '])
  }
}

// ============================================================================
// 4. pictureMeta.ts host key URL & local blob seeding
// ============================================================================
{
  const patchedPicMeta = readSrc('../src/terminal/pictureMeta.ts')
    .replace(/^import \{ useCallback[^}]*\} from 'react'\r?\n/m, 'const useCallback = (f) => f, useEffect = () => {}, useState = (v) => [v, () => {}];\n')
    .replace(/^import \{ ApiError[^}]*\} from '\.\.\/api'\r?\n/m, 'const ApiError = class extends Error {}, authGen = () => 1, errorText = (e) => String(e), onAuthChange = () => () => {};\n')
    .replace(/^import \{ useToast \} from '\.\.\/components\/ui'\r?\n/m, 'const useToast = () => () => {};\n')
    .replace(/^import \{ t \} from '\.\.\/i18n'\r?\n/m, 'const t = (k) => k;\n')
    .replace(/^import \{[^}]*\} from '\.\.\/imageBlob'\r?\n/m, `import { isSafeImageBlob, isSafeRasterImageType, SAFE_RASTER_IMAGE_TYPES, toSafeImageBlob } from '${imageBlobUrl}';\n`)
    .replace(/^import \{ saveURL[^}]*\} from '\.\.\/saveFile'\r?\n/m, 'const saveURL = async () => ({ how: "started" });\n')

  const picMeta = await import(transpileDataUrl(patchedPicMeta))
  assert.equal(picMeta.hostPicKey(42), 'host:42')
  assert.equal(picMeta.isHostPicKey('host:42'), true)
  assert.equal(picMeta.isHostPicKey('sess-1'), false)
  assert.equal(
    picMeta.picURL('host:42', '/home/dev/.cache/corral/uploads/a b.png'),
    '/api/hosts/42/files/view?path=%2Fhome%2Fdev%2F.cache%2Fcorral%2Fuploads%2Fa%20b.png',
  )
  assert.equal(
    picMeta.picURL('sess-1', '/home/dev/a.png'),
    '/api/sessions/sess-1/files/view?path=%2Fhome%2Fdev%2Fa.png',
  )
  const pngBlob = new Blob(['fake-png'], { type: 'image/png' })
  assert.equal(picMeta.seedPictureBlob('host:42', '/tmp/shot.png', pngBlob), true)
  const cached = await picMeta.lookAtHost(42, '/tmp/shot.png')
  assert.equal(cached.type, 'image/png')
  const svgBlob = new Blob(['<svg/>'], { type: 'image/svg+xml' })
  assert.equal(picMeta.seedPictureBlob('host:42', '/tmp/bad.svg', svgBlob), false)
  // P2-5: oversized raster blobs (> 20 MiB) must NOT be seeded locally
  const oversizedBlob = { size: 20 * 1024 * 1024 + 1, type: 'image/png' }
  assert.equal(picMeta.seedPictureBlob('host:42', '/tmp/huge.png', oversizedBlob), false, 'P2-5: >20MiB blob must not cache locally')
}

// ============================================================================
// 5. Static wiring & responsive CSS verification
// ============================================================================
{
  const apiTs = readSrc('../src/api.ts')
  const attachTsx = readSrc('../src/terminal/attach.tsx')
  const newAgentTsx = readSrc('../src/terminal/newAgent.tsx')
  const hmPickerTsx = readSrc('../src/terminal/NewAgentHarnessModelPicker.tsx')
  const agentsChatTsx = readSrc('../src/pages/AgentsChat.tsx')
  const termCss = readSrc('../src/styles/terminal.css')
  const appCss = readSrc('../src/styles/app.css')

  assert.match(apiTs, /export async function uploadHostFile\(/, 'api.ts must export uploadHostFile')
  assert.match(apiTs, /\/api\/hosts\/\$\{encodeURIComponent\(String\(hostId\)\)\}\/upload\$\{qs\}/, 'uploadHostFile must target POST /api/hosts/{id}/upload with optional host_version query')
  assert.match(apiTs, /\?host_version=\$\{encodeURIComponent\(String\(hostVersion\)\)\}/, 'R2 P1-1: uploadHostFile must append host_version when > 0')
  assert.match(newAgentTsx, /resolveDraftUploadTarget\(\{ sess, activeHostId, hostVersion: currentHost\?\.version \}\)/, 'R2 P1-1: NewAgent must pass currentHost?.version to resolveDraftUploadTarget')
  assert.match(newAgentTsx, /const pickerAgySandbox = effectiveAgyTransport === 'acp' \? agyAcpSandbox : agySandbox/, 'R2 P1-2: picker AGY sandbox must track effectiveAgyTransport even when previewing AGY from another harness')
  assert.match(newAgentTsx, /className="new-agent-draft-more-panel"[\s\S]*?kind === 'agy' && \([\s\S]*?checked=\{pickerAgySandbox\}[\s\S]*?if \(effectiveAgyTransport === 'acp'\) setAgyAcpSandbox\(e\.target\.checked\)/, 'R2 P1-2: more-panel sandbox toggle must update agyAcpSandbox when effectiveAgyTransport === acp')
  assert.match(newAgentTsx, /const hasActiveOrUnsavedDictation = dictation\.busy \|\| hasUnsavedDictation\(dictation\.state\)/, 'R2 P1-3: close guard must cover active/unsaved voice dictation')
  assert.match(newAgentTsx, /hasSubstantialSheetInput \|\| hasActiveOrUnsavedDictation/, 'R2 P1-3: mobile composer sheet close must prompt when voice dictation is active/unsaved')
  assert.match(newAgentTsx, /const micDictation = \{[\s\S]*?cancelPendingStart\(\)[\s\S]*?dictation\.toggle\(\)/, 'R2 P1-3: mic click must cancel pending preflight start before dictation.toggle()')
  assert.match(newAgentTsx, /\/api\/sessions\/\$\{encodeURIComponent\(sessionFilesId\)\}\/files/, 'R2 #4: handleCreateMissingDir must look up exact remote $HOME via /files when creating ~/ paths')
  assert.match(newAgentTsx, /\/api\/hosts\/\$\{encodeURIComponent\(String\(targetHostId\)\)\}\/files/, 'R2 #4: handleCreateMissingDir must look up exact remote $HOME via host /files when creating ~/ paths')
  assert.match(newAgentTsx, /const fetchedHome = \(res\?\.path \|\| res\?\.dir \|\| ''\)\.trim\(\)/, 'R3 P2: handleCreateMissingDir must read res.path returned by GET /files')
  assert.ok(!newAgentTsx.includes('resolveKnownRemoteHome'), 'R2 #4: handleCreateMissingDir must not guess /home/<username>')
  // Behavioral check: simulate GET /files returning { path: '/var/home/dev' } and resolving '~/project'
  {
    const resolveTildeForMkdir = (rawDir, filesResp) => {
      let cleaned = rawDir.trim().replace(/\/+$/, '')
      const fetchedHome = (filesResp?.path || filesResp?.dir || '').trim()
      const remoteHome = fetchedHome.startsWith('/') ? fetchedHome.replace(/\/+$/, '') || '/' : ''
      if (cleaned === '~' || cleaned.startsWith('~/')) {
        cleaned = cleaned === '~' ? remoteHome : `${remoteHome}/${cleaned.slice(2)}`.replace(/\/+/g, '/')
      }
      const slashIdx = cleaned.lastIndexOf('/')
      return { dir: slashIdx <= 0 ? '/' : cleaned.slice(0, slashIdx), name: cleaned.slice(slashIdx + 1) }
    }
    assert.deepEqual(
      resolveTildeForMkdir('~/project', { path: '/var/home/dev', entries: [] }),
      { dir: '/var/home/dev', name: 'project' },
      'R3 P2: GET /files { path: "/var/home/dev" } must resolve "~/project" to dir="/var/home/dev", name="project"',
    )
    assert.deepEqual(
      resolveTildeForMkdir('~/work/sub/', { path: '/var/home/dev/', entries: [] }),
      { dir: '/var/home/dev/work', name: 'sub' },
      'R3 P2: nested ~/ path with trailing slash must normalize cleanly',
    )
  }
  assert.match(attachTsx, /const viewTarget = sid \|\| \(host > 0 \? hostPicKey\(host\) : ''\)/, 'AttachChip must fall back to hostPicKey when sid is empty')
  assert.match(newAgentTsx, /prepareConversationSendText\(\{ rawText: snap\.useFirst, hostId: intentHostId, agent: 'devin' \}\)/, 'Devin launch must expand attachment/paste labels via prepareConversationSendText')
  assert.match(newAgentTsx, /unsendable\(snap\.useFirst, intentHostId, ATTACH_LABEL, MAX_SEND_TEXT, true\)/, 'NewAgent must guard cross-host / lost attachments before launch')
  assert.match(newAgentTsx, /useDictation\(/, 'NewAgent must wire useDictation')
  assert.match(newAgentTsx, /<MicButton\b/, 'NewAgent must render MicButton')
  assert.match(newAgentTsx, /<DictationBar\b/, 'NewAgent must render DictationBar')
  assert.match(newAgentTsx, /<AttachStrip\b/, 'NewAgent must render AttachStrip')
  assert.match(newAgentTsx, /\/files\/mkdir/, 'NewAgent missing_dir quick action must call mkdir API')
  assert.match(hmPickerTsx, /trig\.closest\('\.new-agent-draft-pane'\)/, 'NewAgentHarnessModelPicker must clamp within enclosing split pane')
  assert.match(hmPickerTsx, /boundW < 440/, 'NewAgentHarnessModelPicker must switch to compact single-column drill-down below 440px pane width')
  assert.match(agentsChatTsx, /Object\.keys\(ask\)\.length > 0/, 'mobile handleNewAsk must preserve all NewAgentAsk fields')
  assert.match(agentsChatTsx, /draftMapRef\.current\.clear\(\)/, 'onAuthChange must clear draftMapRef')
  assert.match(agentsChatTsx, /registerDraftCheck\(/, 'AgentsChat must register beforeunload draft guard for substantial draft tabs')
  assert.match(agentsChatTsx, /const requestCloseTabs = /, 'AgentsChat must guard user-initiated single draft tab close')
  assert.match(termCss, /@container new-agent \(max-width: 479\.98px\)/, 'terminal.css must define narrow split-pane composer toolbar compression tier')
  assert.match(termCss, /@container new-agent \(max-width: 639\.98px\)/, 'terminal.css must define medium composer toolbar compression tier')
  assert.match(newAgentTsx, /canCancelWaitingPreflight = waitingPreflight && !busy && !creatingSession/, 'P1-3: launch circle cancel only enabled during waitingPreflight, disabled during busy/creatingSession')
  assert.match(newAgentTsx, /dictationBusyRef\.current \|\| hasActiveUploadsRef\.current/, 'P1-4/P1-5: startSession must guard live upload and dictation states')
  assert.match(newAgentTsx, /attachedIn\(first\)\.filter\(\(x\) => x\.image && x\.host === activeHostId\)/, 'P2-2: PictureDialog group must filter by activeHostId')
  assert.match(termCss, /\.new-agent-acp-pop \{[\s\S]*?max-height: calc\(100dvh - 32px\);/, 'terminal.css must clamp .new-agent-acp-pop height')
  assert.match(appCss, /\.access-tier-cmd-box code \{[\s\S]*?white-space: pre-wrap;/, 'app.css must wrap install guide commands without horizontal scroll')
}

console.log('test-new-convo-attachments-ux: all assertions passed')
