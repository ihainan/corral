import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/apiError.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { parseApiError } = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

// 1. Real Bedrock + multi-proxy request-id error from user report (#14)
const bedrock =
  "API Error: 400 InvokeModelWithResponseStream: operation error Bedrock Runtime: InvokeModelWithResponseStream, https response error StatusCode: 400, RequestID: 605b70fe-80d0-cb42-92d2-7c4acacfe38b, ValidationException: ..display: Input should be 'summarized', 'omitted' (request id: 202611211429542032214808268d9d6Aqpo0Yfi) (request id: 202611211429524604471748268d9d6lxTN5zC5) (request id: 202611211429522483495388268d9d6oRj2xSSM)"
const p1 = parseApiError(bedrock)
assert.ok(p1)
assert.equal(p1.status, '400')
assert.equal(p1.operation, 'Bedrock Runtime · InvokeModelWithResponseStream')
assert.equal(p1.headline, "ValidationException: ..display: Input should be 'summarized', 'omitted'")
assert.deepEqual(p1.requestIds, [
  '202611211429542032214808268d9d6Aqpo0Yfi',
  '202611211429524604471748268d9d6lxTN5zC5',
  '202611211429522483495388268d9d6oRj2xSSM',
  '605b70fe-80d0-cb42-92d2-7c4acacfe38b',
])

// 2. Anthropic JSON API error
const anthropic = 'API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}'
const p2 = parseApiError(anthropic)
assert.ok(p2)
assert.equal(p2.status, '529')
assert.equal(p2.headline, 'overloaded_error: Overloaded')
assert.deepEqual(p2.requestIds, [])

// 3. Normal assistant message must NOT be parsed as API error
assert.equal(parseApiError('Here is how to fix API Error: 400 in your code.'), null)
assert.equal(parseApiError('API Error: 400\n```json\n{}\n```'), null)

// 4. ApiError.human for bad_origin includes current window.location.origin and CORRAL_PUBLIC_URL guidance.
function loadTs(relPath, extraImports = {}) {
  let code = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    code = code.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText: js } = ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'en' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'en' } }
globalThis.window = { location: { origin: 'http://127.0.0.1:8080' } }

const i18nUrl = loadTs('../src/i18n.ts')
const apiUrl = loadTs('../src/api.ts', { './i18n': i18nUrl })
const i18n = await import(i18nUrl)
const { ApiError, errorText } = await import(apiUrl)

const badOriginErr = new ApiError(403, 'bad_origin', 'request did not come from this site')

i18n.setLang('en')
assert.equal(
  badOriginErr.human,
  "This page is open at http://127.0.0.1:8080, which isn't the address Corral is configured for. Open Corral at its configured address, or set CORRAL_PUBLIC_URL to the address you use in the browser and restart Corral.",
)
assert.equal(errorText(badOriginErr), badOriginErr.human)

i18n.setLang('zh-CN')
assert.equal(
  badOriginErr.human,
  '当前页面地址 http://127.0.0.1:8080 与 Corral 配置的访问地址不一致。请改用配置的地址打开，或把 CORRAL_PUBLIC_URL 设为你在浏览器里打开的地址后重启 Corral。',
)

globalThis.window.location.origin = 'https://other.example:8443'
i18n.setLang('en')
assert.ok(badOriginErr.human.includes('https://other.example:8443'))
assert.ok(badOriginErr.human.includes('CORRAL_PUBLIC_URL'))

console.log('apiError: all tests passed')
