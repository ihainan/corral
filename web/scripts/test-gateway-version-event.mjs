import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'en' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'en' } }

const win = new EventTarget()
globalThis.window = win

const i18nUrl = loadTs('../src/i18n.ts')
const apiUrl = loadTs('../src/api.ts', { './i18n': i18nUrl })
const { api, noteGatewayVersion, probeBootstrap, VERSION_EVENT } = await import(apiUrl)

const received = []
win.addEventListener(VERSION_EVENT, (e) => {
  received.push(e.detail)
})

let nextResponse = null
globalThis.fetch = async () => nextResponse()

function makeRes(body, { status = 200, version } = {}) {
  const headers = new Headers()
  if (version !== undefined) headers.set('X-Corral-Version', version)
  return new Response(JSON.stringify(body), { status, headers })
}

// 1. Response without X-Corral-Version header must not dispatch VERSION_EVENT.
nextResponse = () => makeRes({ ok: true })
await api('GET', '/api/bootstrap')
assert.deepEqual(received, [])

// 2. Blank header value must not dispatch VERSION_EVENT.
nextResponse = () => makeRes({ ok: true }, { version: '   ' })
await api('GET', '/api/sessions')
assert.deepEqual(received, [])

// 3. Two responses with the same version header dispatch only once.
nextResponse = () => makeRes({ ok: true }, { version: 'v1.0.0' })
await api('GET', '/api/sessions')
nextResponse = () => makeRes({ ok: true }, { version: 'v1.0.0' })
await api('GET', '/api/sessions')
assert.deepEqual(received, ['v1.0.0'])

// 4. Changing version header dispatches again; repeating the new version does not.
nextResponse = () => makeRes({ ok: true }, { version: 'v1.1.0' })
await api('GET', '/api/sessions')
nextResponse = () => makeRes({ ok: true }, { version: 'v1.1.0' })
await api('GET', '/api/sessions')
assert.deepEqual(received, ['v1.0.0', 'v1.1.0'])

// 5. Non-2xx response with a new version header still dispatches before throwing ApiError.
nextResponse = () => makeRes({ error: 'conflict', message: 'conflict' }, { status: 409, version: 'v1.2.0' })
await assert.rejects(() => api('POST', '/api/sessions'), (err) => err && err.status === 409)
assert.deepEqual(received, ['v1.0.0', 'v1.1.0', 'v1.2.0'])

// 6. probeBootstrap also inspects X-Corral-Version and stays quiet when absent.
nextResponse = () => makeRes({ instance: 'abc', user: null })
await probeBootstrap()
assert.deepEqual(received, ['v1.0.0', 'v1.1.0', 'v1.2.0'])

nextResponse = () => makeRes({ instance: 'def', user: { id: 1 } }, { version: 'v1.3.0' })
await probeBootstrap()
assert.deepEqual(received, ['v1.0.0', 'v1.1.0', 'v1.2.0', 'v1.3.0'])

// 6b. Exported noteGatewayVersion dispatches on change, deduplicates repeats, and ignores blanks.
noteGatewayVersion('')
noteGatewayVersion('   ')
noteGatewayVersion('v1.3.0')
assert.deepEqual(received, ['v1.0.0', 'v1.1.0', 'v1.2.0', 'v1.3.0'])
noteGatewayVersion('v1.4.0')
noteGatewayVersion('v1.4.0')
assert.deepEqual(received, ['v1.0.0', 'v1.1.0', 'v1.2.0', 'v1.3.0', 'v1.4.0'])

// 7. No circular dependency: VERSION_EVENT is exported from api.ts and imported by app.tsx and Terminal.tsx.
const apiSrc = readFileSync(fileURLToPath(new URL('../src/api.ts', import.meta.url)), 'utf8')
const appSrc = readFileSync(fileURLToPath(new URL('../src/app.tsx', import.meta.url)), 'utf8')
const termSrc = readFileSync(fileURLToPath(new URL('../src/pages/Terminal.tsx', import.meta.url)), 'utf8')
assert.ok(!apiSrc.includes('./app'), 'api.ts must not depend on app.tsx')
assert.ok(!appSrc.includes('export const VERSION_EVENT'), 'app.tsx should import VERSION_EVENT from api.ts')
assert.ok(appSrc.includes('VERSION_EVENT'), 'app.tsx must still listen for VERSION_EVENT')
assert.ok(termSrc.includes('VERSION_EVENT') && !termSrc.includes("VERSION_EVENT } from '../app'"), 'Terminal.tsx should import VERSION_EVENT from ../api')

console.log('gateway version event: all tests passed')
