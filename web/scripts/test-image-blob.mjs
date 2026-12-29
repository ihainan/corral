import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const parseTsx = (rel) => ts.createSourceFile(rel, readSrc(rel), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)

function transpileModuleBody(rel) {
  const src = readSrc(rel)
  return ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  }).outputText
}

function loadPure(rel) {
  const code = transpileModuleBody(rel)
  const mod = { exports: {} }
  new Function('exports', 'module', code)(mod.exports, mod)
  return mod.exports
}

function transpileDecl(srcFile, name) {
  const node = srcFile.statements.find(
    (s) =>
      (ts.isFunctionDeclaration(s) && s.name?.text === name) ||
      (ts.isClassDeclaration(s) && s.name?.text === name) ||
      (ts.isVariableStatement(s) && s.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === name)),
  )
  assert.ok(node, `expected declaration ${name} in ${srcFile.fileName}`)
  const raw = node.getText(srcFile).replace(/^export\s+/, '')
  return ts.transpileModule(raw, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  }).outputText
}

const imageBlob = loadPure('../src/imageBlob.ts')
const { SAFE_RASTER_IMAGE_TYPES, isSafeRasterImageType, isSafeImageBlob, toSafeImageBlob } = imageBlob

// ============================================================================
// 1. Raster MIME allowlist: allows only explicit raster bitmap types
// ============================================================================
{
  const allowed = [
    'image/png',
    'image/jpeg',
    'image/gif',
    'image/webp',
    'image/avif',
    'image/bmp',
    'image/x-icon',
    'image/vnd.microsoft.icon',
  ]
  for (const mime of allowed) {
    assert.equal(SAFE_RASTER_IMAGE_TYPES.has(mime), true, `${mime} must be in SAFE_RASTER_IMAGE_TYPES`)
    assert.equal(isSafeRasterImageType(mime), true, `${mime} must be accepted`)
    assert.equal(isSafeRasterImageType(mime.toUpperCase() + '; charset=binary'), true, `${mime} with params/case must be accepted`)
    const b = new Blob(['x'], { type: mime })
    assert.equal(isSafeImageBlob(b), true, `Blob(${mime}) must be safe`)
    const safe = toSafeImageBlob(b)
    assert.ok(safe, `toSafeImageBlob(${mime}) must return Blob`)
    assert.equal(safe.type, mime)
  }

  const refused = [
    'image/svg+xml',
    'image/svg+xml; charset=utf-8',
    'IMAGE/SVG+XML',
    'text/html',
    'text/html; charset=utf-8',
    'application/xhtml+xml',
    'application/xml',
    'text/xml',
    'text/javascript',
    'application/javascript',
    'application/octet-stream',
    'text/plain',
    '',
    '   ',
    null,
    undefined,
  ]
  for (const mime of refused) {
    assert.equal(isSafeRasterImageType(mime), false, `${String(mime)} must be refused`)
    if (typeof mime === 'string') {
      const b = new Blob(['<svg onload=alert(1)/>'], { type: mime })
      assert.equal(isSafeImageBlob(b), false, `Blob(${mime}) must be refused`)
      assert.equal(toSafeImageBlob(b), null, `toSafeImageBlob(${mime}) must return null`)
      if (mime.trim() !== '') {
        assert.equal(toSafeImageBlob(b, 'image/png'), null, `non-empty unsafe Blob(${mime}) must never be overridden by fallback`)
      }
    }
  }

  // Empty blob.type with safe fallback header type produces a Blob with canonical raster type:
  const untyped = new Blob(['png-bytes'])
  assert.equal(isSafeImageBlob(untyped), false, 'untyped Blob must not pass isSafeImageBlob')
  const withFallback = toSafeImageBlob(untyped, 'IMAGE/PNG; charset=binary')
  assert.ok(withFallback, 'untyped Blob with safe raster fallback should be wrapped')
  assert.equal(withFallback.type, 'image/png')
  assert.equal(toSafeImageBlob(untyped, 'image/svg+xml'), null, 'untyped Blob with SVG fallback must be refused')
  assert.equal(toSafeImageBlob(untyped, 'text/html'), null, 'untyped Blob with HTML fallback must be refused')
}

// ============================================================================
// 2. useObjectURL in picture.tsx: enforces raster allowlist before createObjectURL
// ============================================================================
{
  const pictureFile = parseTsx('../src/terminal/pictureMeta.ts')
  const useObjectURLCode = transpileDecl(pictureFile, 'useObjectURL')

  let state = null
  let cleanup = null
  const created = []
  const revoked = []

  const env = {
    isSafeImageBlob,
    useState(init) {
      return [state, (v) => { state = typeof v === 'function' ? v(state) : v }]
    },
    useEffect(fn) {
      if (cleanup) cleanup()
      cleanup = fn() ?? null
    },
    URL: {
      createObjectURL(b) {
        const u = `blob:https://gateway.test/${created.length + 1}`
        created.push({ url: u, type: b.type })
        return u
      },
      revokeObjectURL(u) {
        revoked.push(u)
      },
    },
  }

  const useObjectURL = new Function('env', `with (env) {\n${useObjectURLCode}\nreturn useObjectURL\n}`)(env)

  // Refused types must NEVER trigger URL.createObjectURL:
  for (const bad of [
    null,
    new Blob(['<svg/>'], { type: 'image/svg+xml' }),
    new Blob(['<html/>'], { type: 'text/html' }),
    new Blob(['<html/>'], { type: 'application/xhtml+xml' }),
    new Blob(['bytes'], { type: 'application/octet-stream' }),
    new Blob(['unknown']),
  ]) {
    useObjectURL(bad)
    assert.equal(state, null, `useObjectURL must keep null state for ${bad ? bad.type || '(empty)' : 'null'}`)
  }
  assert.equal(created.length, 0, 'URL.createObjectURL must never be called for non-raster/unknown blobs')

  // Allowed raster types DO create and revoke object URLs:
  useObjectURL(new Blob(['png'], { type: 'image/png' }))
  assert.equal(created.length, 1)
  assert.equal(created[0].type, 'image/png')
  assert.equal(state, created[0].url)

  useObjectURL(new Blob(['ico'], { type: 'image/x-icon' }))
  assert.equal(created.length, 2)
  assert.equal(revoked.length, 1)
  assert.equal(revoked[0], created[0].url)

  // Switching to an unsafe SVG blob must revoke the prior URL and refuse to create a new one:
  useObjectURL(new Blob(['<svg/>'], { type: 'image/svg+xml' }))
  assert.equal(created.length, 2, 'switching to SVG blob must not call createObjectURL')
  assert.equal(revoked.length, 2, 'prior object URL must be revoked')
  assert.equal(state, null)
}

// ============================================================================
// 3. fetchPicture in picture.tsx: refuses SVG/HTML/unknown Content-Type from server
// ============================================================================
{
  const pictureFile = parseTsx('../src/terminal/pictureMeta.ts')
  const names = ['LOG_PIC', 'isLogPic', 'picURL', 'KEEP', 'kept', 'came', 'keyOf', 'keep', 'fetchPicture']
  const code = names.map((n) => transpileDecl(pictureFile, n)).join('\n')

  class FakeApiError extends Error {
    constructor(status, code, message) {
      super(message)
      this.status = status
      this.code = code
    }
  }

  let nextRes = null
  const env = {
    ApiError: FakeApiError,
    authGen: () => 1,
    isSafeRasterImageType,
    toSafeImageBlob,
    fetch: async () => nextRes,
    setTimeout,
  }
  const { fetchPicture } = new Function('env', `with (env) {\n${code}\nreturn { fetchPicture }\n}`)(env)

  const makeRes = (contentType, blobType = contentType) => ({
    ok: true,
    status: 200,
    statusText: 'OK',
    headers: new Headers(contentType ? { 'content-type': contentType } : {}),
    blob: async () => new Blob(['data'], { type: blobType }),
  })

  // Raster image succeeds:
  nextRes = makeRes('image/png')
  const okBlob = await fetchPicture({ sid: 's1', path: '/tmp/a.png', gen: 1 })
  assert.equal(okBlob.type, 'image/png')

  // Unsafe Content-Types are rejected with 415 not_an_image:
  for (const [hdr, bt] of [
    ['image/svg+xml', 'image/svg+xml'],
    ['text/html; charset=utf-8', 'text/html'],
    ['application/octet-stream', 'application/octet-stream'],
    ['', ''],
    ['image/png', 'image/svg+xml'],
  ]) {
    nextRes = makeRes(hdr, bt)
    await assert.rejects(
      () => fetchPicture({ sid: 's1', path: '/tmp/bad', gen: 1 }),
      (e) => e instanceof FakeApiError && e.status === 415 && e.code === 'not_an_image',
      `fetchPicture must reject header=${hdr} blob=${bt}`,
    )
  }
}

// ============================================================================
// 4. squareAvatar in Avatar.tsx: refuses SVG/HTML/unknown before createObjectURL
// ============================================================================
{
  const avatarFile = parseTsx('../src/components/Avatar.tsx')
  const names = ['AVATAR_SIDE', 'AVATAR_MAX_BYTES', 'AVATAR_MAX_PIXELS', 'AVATAR_MAX_FILE', 'AvatarTooLarge', 'pictureSize', 'squareAvatar']
  const code = names.map((n) => transpileDecl(avatarFile, n)).join('\n')

  let createdCount = 0
  const env = {
    toSafeImageBlob,
    URL: {
      createObjectURL() {
        createdCount++
        return 'blob:test/1'
      },
      revokeObjectURL() {},
    },
  }
  const { squareAvatar } = new Function('env', `with (env) {\n${code}\nreturn { squareAvatar }\n}`)(env)

  for (const bad of [
    new Blob(['<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>'], { type: 'image/svg+xml' }),
    new Blob(['<html><script>alert(1)</script></html>'], { type: 'text/html' }),
    new Blob(['raw']),
  ]) {
    await assert.rejects(() => squareAvatar(bad), /unsupported picture type/)
  }
  assert.equal(createdCount, 0, 'squareAvatar must never call createObjectURL for SVG/HTML/unknown blobs')
}

// ============================================================================
// 5. No remaining SVG/HTML same-origin blob: preview paths in web/src
// ============================================================================
{
  const textPreviewSrc = readSrc('../src/terminal/textPreview.tsx')
  assert.doesNotMatch(textPreviewSrc, /createObjectURL|useObjectURL|new\s+Blob\b/, 'textPreview.tsx must not use blob URLs')
  assert.match(textPreviewSrc, /\/files\/svg\?path=/, 'textPreview.tsx must load SVG previews from /files/svg')

  const saveFileSrc = readSrc('../src/saveFile.ts')
  assert.match(saveFileSrc, /type:\s*'application\/octet-stream'/, 'saveFile fallback object URL must force application/octet-stream')
}

console.log('image-blob: all tests passed')
