import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}) {
  const src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  let { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.ReactJSX,
    },
  })
  for (const [spec, url] of Object.entries(extraImports)) {
    outputText = outputText.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

globalThis.window = {
  innerWidth: 1200,
  innerHeight: 800,
  localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
}
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const connectLogicUrl = loadTs('../src/connectLogic.ts')
const connectLogic = await import(connectLogicUrl)

// 1. i18n copy exists in both zh-CN and en without exclamation marks.
for (const lang of ['zh-CN', 'en']) {
  i18n.setLang(lang)
  assert.ok(i18n.hasKey('connect.sessionListChangedRepick'), `missing ${lang} key`)
  const msg = i18n.t('connect.sessionListChangedRepick')
  assert.ok(msg.length > 0 && msg !== 'connect.sessionListChangedRepick')
  assert.ok(!msg.includes('!') && !msg.includes('！'))
}
i18n.setLang('zh-CN')

// 2. resolveSessionListChanged: with refreshed choose vs without refreshed choose.
{
  const host = {
    capabilities: { tmux: 'installed', herdr: 'missing' },
    corrald_running: false,
    experience_level: 'tmux',
  }
  const withChoose = connectLogic.resolveSessionListChanged(
    {
      choose: {
        tmux: true,
        tmux_sessions: [{ id: '$2', name: 'fresh', windows: 1, attached: false }],
        herdr: false,
        herdr_sessions: [],
      },
      running: [],
      pending: 'tok-fresh',
    },
    host,
    undefined,
    'refreshed msg',
    'repick msg',
  )
  assert.equal(withChoose.refreshed, true)
  assert.equal(withChoose.found.pending, 'tok-fresh')
  assert.equal(withChoose.found.choose.tmux_sessions.length, 1)
  assert.equal(withChoose.bannerError, 'refreshed msg')

  // Without `choose`: clears stale pending token and stale session rows, keeps picker open with repick message.
  const prevFound = {
    choose: {
      tmux: true,
      tmux_socket: '/tmp/tmux-custom',
      tmux_sessions: [{ id: '$1', name: 'stale', windows: 1, attached: false }],
      herdr: false,
      herdr_sessions: [],
    },
    running: [],
    pending: 'tok-stale',
  }
  const withoutChoose = connectLogic.resolveSessionListChanged(
    {},
    host,
    prevFound,
    'refreshed msg',
    'repick msg',
  )
  assert.equal(withoutChoose.refreshed, false)
  assert.equal(withoutChoose.found.pending, '')
  assert.deepEqual(withoutChoose.found.choose.tmux_sessions, [])
  assert.equal(withoutChoose.found.choose.tmux, true)
  assert.equal(withoutChoose.found.choose.tmux_socket, '/tmp/tmux-custom')
  assert.equal(withoutChoose.bannerError, 'repick msg')
}

// 3. End-to-end useConnect test: receiving session_list_changed WITHOUT `choose` on a
//    non-interactive host must NOT auto-retry POST /api/sessions with open=null; it must
//    open OpenPicker so the user explicitly confirms what to open next.
{
  const apiCalls = []
  let pendingState = null
  const refs = []
  let refIdx = 0
  let stateIdx = 0
  const states = []

  class FakeApiError extends Error {
    constructor(code, human, extra = {}) {
      super(human)
      this.code = code
      this.human = human
      this.extra = extra
    }
  }

  globalThis.__testConnectApi = async (method, path, body) => {
    apiCalls.push({ method, path, body })
    throw new FakeApiError('session_list_changed', '会话列表已变化', {})
  }
  globalThis.__testConnectHooks = {
    useState(init) {
      const idx = stateIdx++
      if (!(idx in states)) states[idx] = typeof init === 'function' ? init() : init
      const set = (v) => {
        states[idx] = typeof v === 'function' ? v(states[idx]) : v
        if (idx === 1) pendingState = states[idx]
      }
      return [states[idx], set]
    },
    useRef(init) {
      const idx = refIdx++
      if (!(idx in refs)) refs[idx] = { current: init }
      return refs[idx]
    },
    useEffect() {},
  }
  globalThis.__testConnectApiErr = FakeApiError

  const reactStub = `data:text/javascript;base64,${Buffer.from(`
    export const useState = (i) => globalThis.__testConnectHooks.useState(i)
    export const useRef = (i) => globalThis.__testConnectHooks.useRef(i)
    export const useEffect = (f, d) => globalThis.__testConnectHooks.useEffect(f, d)
  `).toString('base64')}`
  const jsxStub = `data:text/javascript;base64,${Buffer.from(`
    export const jsx = (type, props) => ({ type, props })
    export const jsxs = (type, props) => ({ type, props })
    export const Fragment = Symbol('Fragment')
  `).toString('base64')}`
  const lucideStub = `data:text/javascript;base64,${Buffer.from(`
    export const Lock = () => null
    export const ShieldAlert = () => null
  `).toString('base64')}`
  const apiStub = `data:text/javascript;base64,${Buffer.from(`
    export const ApiError = globalThis.__testConnectApiErr
    export const api = (m, p, b) => globalThis.__testConnectApi(m, p, b)
    export const authGen = () => 1
    export const choiceOf = () => undefined
    export const errorText = (e) => String(e)
  `).toString('base64')}`
  const routerStub = `data:text/javascript;base64,${Buffer.from('export const navigate = () => {}').toString('base64')}`
  const uiStub = `data:text/javascript;base64,${Buffer.from(`
    export const Dialog = () => null
    export const Field = () => null
    export const useToast = () => () => {}
  `).toString('base64')}`
  const pickerStub = `data:text/javascript;base64,${Buffer.from(`
    export const OpenPicker = function OpenPicker() { return null }
    export const rememberChoice = () => {}
  `).toString('base64')}`
  const hintStub = `data:text/javascript;base64,${Buffer.from('export const installHintSyncSeq = () => 1').toString('base64')}`
  const hostKeyDlgStub = `data:text/javascript;base64,${Buffer.from('export const HostKeyDialog = () => null').toString('base64')}`

  const connectUrl = loadTs('../src/connect.tsx', {
    react: reactStub,
    'react/jsx-runtime': jsxStub,
    'lucide-react': lucideStub,
    './api': apiStub,
    './i18n': i18nUrl,
    './router': routerStub,
    './components/ui': uiStub,
    './components/HostKeyDialog': hostKeyDlgStub,
    './pages/OpenPicker': pickerStub,
    './connectLogic': connectLogicUrl,
    './terminal/accessHint': hintStub,
  })
  const { useConnect } = await import(connectUrl)

  let openedSession = null
  const hook = useConnect((s) => {
    openedSession = s
  })
  const host = {
    id: 7,
    name: 'prod-box',
    address: '10.0.0.7',
    port: 22,
    username: 'alice',
    auth: 'key',
    capabilities: { tmux: 'installed', herdr: 'missing' },
  }
  hook.connect(host, { kind: 'tmux', name: 'work', session_id: '$5' })
  await new Promise((r) => setTimeout(r, 30))

  assert.equal(apiCalls.length, 1, 'must NOT auto-retry POST /api/sessions when session_list_changed has no choose list')
  assert.equal(openedSession, null, 'must NOT open a session (e.g. plain shell) automatically')
  assert.ok(pendingState && pendingState.kind === 'choose', 'must open/keep picker for user confirmation')
  assert.equal(pendingState.bannerError, i18n.t('connect.sessionListChangedRepick'))
  assert.deepEqual(pendingState.found.choose.tmux_sessions, [])
  assert.equal(pendingState.found.pending, '')
}

console.log('connect session_list_changed tests: OK')
