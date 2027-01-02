import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const srcDir = join(here, '..', 'src')

// Controllable fake clock + timer queue (tracking active intervals & timeouts).
const realDateNow = Date.now.bind(Date)
let clockMode = 'real'
let fakeNowMs = 1_700_000_000_000
let nextTimerId = 1
const fakeTimers = new Map()

function nowClock() {
  return clockMode === 'fake' ? fakeNowMs : realDateNow()
}
Date.now = () => nowClock()

function fakeSetTimeout(fn, delay = 0) {
  if (clockMode !== 'fake') {
    const id = setTimeout(fn, delay)
    id.unref?.()
    return id
  }
  const id = nextTimerId++
  fakeTimers.set(id, { id, fn, at: fakeNowMs + Math.max(0, Number(delay) || 0), interval: 0 })
  return id
}
function fakeClearTimeout(id) {
  if (clockMode !== 'fake') return clearTimeout(id)
  fakeTimers.delete(id)
}
function fakeSetInterval(fn, delay = 0) {
  if (clockMode !== 'fake') {
    const id = setInterval(fn, delay)
    id.unref?.()
    return id
  }
  const id = nextTimerId++
  const ms = Math.max(1, Number(delay) || 1)
  fakeTimers.set(id, { id, fn, at: fakeNowMs + ms, interval: ms })
  return id
}
function fakeClearInterval(id) {
  if (clockMode !== 'fake') return clearInterval(id)
  fakeTimers.delete(id)
}
function activeIntervalCount() {
  let n = 0
  for (const t of fakeTimers.values()) {
    if (t.interval > 0) n++
  }
  return n
}
function advanceFakeClock(ms) {
  const target = fakeNowMs + ms
  let fired = 0
  while (true) {
    let earliest = null
    for (const entry of fakeTimers.values()) {
      if (entry.at <= target && (!earliest || entry.at < earliest.at)) {
        earliest = entry
      }
    }
    if (!earliest) break
    fakeNowMs = earliest.at
    if (earliest.interval > 0) {
      earliest.at += earliest.interval
    } else {
      fakeTimers.delete(earliest.id)
    }
    fired++
    earliest.fn()
  }
  fakeNowMs = target
  return fired
}
function withFakeClock(startMs, fn) {
  clockMode = 'fake'
  fakeNowMs = startMs
  fakeTimers.clear()
  const res = fn()
  if (res && typeof res.then === 'function') {
    return res.finally(() => {
      fakeTimers.clear()
      clockMode = 'real'
    })
  }
  fakeTimers.clear()
  clockMode = 'real'
  return res
}

globalThis.window = {
  setTimeout: fakeSetTimeout,
  clearTimeout: fakeClearTimeout,
  setInterval: fakeSetInterval,
  clearInterval: fakeClearInterval,
}
globalThis.document = { visibilityState: 'visible', hidden: false }

// Reactive stateful React runtime that mirrors React's reconciliation, hook
// slots, effect cleanups, and unmount semantics (including catching skipped
// hooks when a component returns early before its hooks).
function createReactiveReactRuntime() {
  const instances = new Map()
  let currentInst = null
  let rootElement = null
  let currentTree = null
  let rendering = false
  let pendingRerender = false

  function depsChanged(prev, next) {
    if (!prev || !next) return true
    if (prev.length !== next.length) return true
    for (let i = 0; i < next.length; i++) {
      if (!Object.is(prev[i], next[i])) return true
    }
    return false
  }

  function flushRoot() {
    if (rendering) {
      pendingRerender = true
      return currentTree
    }
    do {
      pendingRerender = false
      rendering = true
      const seen = new Set()
      const effectsToRun = []
      try {
        currentTree = rootElement === null ? null : renderNode(rootElement, 'root', seen, effectsToRun)
        for (const [id, inst] of [...instances.entries()]) {
          if (!seen.has(id)) {
            for (const eff of inst.effects) {
              if (eff && typeof eff.cleanup === 'function') {
                try {
                  eff.cleanup()
                } catch {}
              }
            }
            instances.delete(id)
          }
        }
        for (const run of effectsToRun) run()
      } finally {
        rendering = false
      }
    } while (pendingRerender)
    return currentTree
  }

  const ReactShim = {
    Fragment: Symbol.for('react.fragment'),
    createElement(type, props, ...children) {
      const flat = children.length === 0 ? undefined : children.length === 1 ? children[0] : children
      const p = props ? { ...props } : {}
      const key = p.key !== undefined && p.key !== null ? String(p.key) : null
      delete p.key
      if (flat !== undefined) p.children = flat
      return { $$el: true, type, key, props: p }
    },
    useState(init) {
      const inst = currentInst
      const idx = inst.hookIdx++
      if (!(idx in inst.hooks)) {
        inst.hooks[idx] = typeof init === 'function' ? init() : init
      }
      const setState = (val) => {
        const prev = inst.hooks[idx]
        const next = typeof val === 'function' ? val(prev) : val
        if (!Object.is(prev, next)) {
          inst.hooks[idx] = next
          flushRoot()
        }
      }
      return [inst.hooks[idx], setState]
    },
    useRef(init) {
      const inst = currentInst
      const idx = inst.hookIdx++
      if (!(idx in inst.hooks)) {
        inst.hooks[idx] = { current: init }
      }
      return inst.hooks[idx]
    },
    useEffect(fn, deps) {
      const inst = currentInst
      const idx = inst.hookIdx++
      const prev = inst.effects[idx]
      if (!prev || depsChanged(prev.deps, deps)) {
        inst.pendingEffects.push({ idx, fn, deps, prevCleanup: prev?.cleanup })
      }
    },
    useLayoutEffect(fn, deps) {
      return ReactShim.useEffect(fn, deps)
    },
    useMemo(fn, deps) {
      const inst = currentInst
      const idx = inst.hookIdx++
      const prev = inst.hooks[idx]
      if (!prev || depsChanged(prev.deps, deps)) {
        inst.hooks[idx] = { value: fn(), deps }
      }
      return inst.hooks[idx].value
    },
    useCallback(fn, deps) {
      return ReactShim.useMemo(() => fn, deps)
    },
    useContext() {
      return null
    },
  }

  function renderNode(node, path, seen, effectsToRun) {
    if (node === null || node === undefined || typeof node === 'boolean') return null
    if (typeof node === 'string' || typeof node === 'number') return node
    if (Array.isArray(node)) {
      return node.map((child, i) => {
        const seg = child && child.$$el && child.key !== null ? `k:${child.key}` : `i:${i}`
        return renderNode(child, `${path}/${seg}`, seen, effectsToRun)
      })
    }
    if (!node.$$el) return node
    if (node.type === ReactShim.Fragment) {
      return renderNode(node.props.children, `${path}/frag`, seen, effectsToRun)
    }
    if (typeof node.type === 'function') {
      const keySeg = node.key !== null ? `k:${node.key}` : 'nokey'
      const instId = `${path}/${node.type.name || 'anon'}:${keySeg}`
      seen.add(instId)
      let inst = instances.get(instId)
      if (!inst || inst.type !== node.type) {
        if (inst) {
          for (const eff of inst.effects) {
            if (eff && typeof eff.cleanup === 'function') {
              try {
                eff.cleanup()
              } catch {}
            }
          }
        }
        inst = { id: instId, type: node.type, hooks: [], effects: [], pendingEffects: [], hookIdx: 0, lastHookCount: -1 }
        instances.set(instId, inst)
      }
      inst.hookIdx = 0
      inst.pendingEffects = []
      const prevInst = currentInst
      currentInst = inst
      let out
      try {
        out = node.type(node.props)
      } finally {
        currentInst = prevInst
      }
      // Mirror real React's Rules of Hooks invariant: if a component rendered
      // fewer hooks than on its previous render (e.g. early return before hooks),
      // throw immediately — and also surface the bug explicitly.
      if (inst.lastHookCount >= 0 && inst.hookIdx !== inst.lastHookCount) {
        throw new Error(
          `React Rules of Hooks violation in ${node.type.name || 'anon'}: rendered ${inst.hookIdx} hooks, previous render had ${inst.lastHookCount}`,
        )
      }
      inst.lastHookCount = inst.hookIdx
      const pending = inst.pendingEffects
      effectsToRun.push(() => {
        for (const eff of pending) {
          if (typeof eff.prevCleanup === 'function') {
            try {
              eff.prevCleanup()
            } catch {}
          }
          const rec = { deps: eff.deps, cleanup: null }
          inst.effects[eff.idx] = rec
          const cleanup = eff.fn()
          rec.cleanup = typeof cleanup === 'function' ? cleanup : null
        }
      })
      return renderNode(out, instId, seen, effectsToRun)
    }
    return {
      ...node,
      props: {
        ...node.props,
        children: renderNode(node.props.children, `${path}/${String(node.type)}`, seen, effectsToRun),
      },
    }
  }

  return {
    ReactShim,
    mountAndRender(element) {
      rootElement = element
      return flushRoot()
    },
    unmount() {
      rootElement = null
      return flushRoot()
    },
    getTree() {
      return currentTree
    },
    reset() {
      for (const inst of instances.values()) {
        for (const eff of inst.effects) {
          if (eff && typeof eff.cleanup === 'function') {
            try {
              eff.cleanup()
            } catch {}
          }
        }
      }
      instances.clear()
      rootElement = null
      currentTree = null
    },
  }
}

function collectNodes(node, pred, out = []) {
  if (!node || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const c of node) collectNodes(c, pred, out)
    return out
  }
  if (pred(node)) out.push(node)
  if (node.props && node.props.children !== undefined) {
    collectNodes(node.props.children, pred, out)
  }
  return out
}

function textOf(node) {
  if (node === null || node === undefined || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (node.props && node.props.children !== undefined) return textOf(node.props.children)
  return ''
}

const stateful = createReactiveReactRuntime()
globalThis.__ROUND6_REACT__ = stateful.ReactShim

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(`
const R = globalThis.__ROUND6_REACT__;
export const Fragment = R.Fragment;
export const createElement = R.createElement;
export const useState = R.useState;
export const useRef = R.useRef;
export const useEffect = R.useEffect;
export const useLayoutEffect = R.useLayoutEffect;
export const useMemo = R.useMemo;
export const useCallback = R.useCallback;
export const useContext = R.useContext;
export default R;
`).toString('base64')}`

const jsxStubUrl = `data:text/javascript;base64,${Buffer.from(`
const R = globalThis.__ROUND6_REACT__;
export const Fragment = R.Fragment;
export function jsx(type, props, key) {
  const p = key !== undefined ? { ...props, key } : props;
  return R.createElement(type, p);
}
export const jsxs = jsx;
export const jsxDEV = jsx;
`).toString('base64')}`

function makeStubUrl(code) {
  return `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`
}

const cache = new Map()
function transpileFile(absPath, replacements = {}) {
  const key = absPath + JSON.stringify(replacements)
  if (cache.has(key)) return cache.get(key)
  let src = readFileSync(absPath, 'utf8')
  for (const [from, to] of Object.entries(replacements)) {
    src = src.replaceAll(from, to)
  }
  const isTsx = absPath.endsWith('.tsx')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isTsx ? { jsx: ts.JsxEmit.ReactJSX } : {}),
    },
  })
  const rewritten = outputText
    .replaceAll(`'react'`, `'${reactStubUrl}'`)
    .replaceAll(`"react"`, `"${reactStubUrl}"`)
    .replaceAll(`'react/jsx-runtime'`, `'${jsxStubUrl}'`)
    .replaceAll(`"react/jsx-runtime"`, `"${jsxStubUrl}"`)
  const url = `data:text/javascript;base64,${Buffer.from(rewritten).toString('base64')}`
  cache.set(key, url)
  return url
}

globalThis.__ROUND6_API_HANDLER__ = async () => {
  throw new Error('no api handler installed')
}
const apiStubUrl = makeStubUrl(`
export class ApiError extends Error {
  constructor(status, code, message, extra) {
    super(message || code);
    this.status = status;
    this.code = code;
    this.extra = extra;
  }
}
export function errorText(e) { return e instanceof Error ? e.message : String(e); }
export async function api(method, path, body) {
  return globalThis.__ROUND6_API_HANDLER__(method, path, body);
}
`)
const i18nUrl = makeStubUrl(`
export function t(key, vars) {
  if (!vars) return key;
  return key + ':' + JSON.stringify(vars);
}
export function relTime() { return 'just now'; }
export function getLang() { return 'en'; }
`)
const askTextUrl = makeStubUrl(`export function choiceText(s) { return { text: s }; }`)
const ownBoxUrl = makeStubUrl(`
const R = globalThis.__ROUND6_REACT__;
export function OwnBox() { return R.createElement('div', { className: 'own-box-stub' }); }
`)
const showTerminalUrl = makeStubUrl(`export const ShowTerminal = {};`)
const structuredPlanCardUrl = makeStubUrl(`
const R = globalThis.__ROUND6_REACT__;
export function StructuredPlanCard() { return R.createElement('div', { className: 'plan-card-stub' }); }
`)
const sendTextUrl = transpileFile(join(srcDir, 'terminal', 'sendText.ts'))
const pushEventsLogicUrl = transpileFile(join(srcDir, 'terminal', 'pushEventsLogic.ts'))
const approvalReceiptLogicUrl = transpileFile(join(srcDir, 'terminal', 'approvalReceiptLogic.ts'))
const structuredPermLogicUrl = transpileFile(join(srcDir, 'terminal', 'structuredPermLogic.ts'), {
  "'./sendText'": `'${sendTextUrl}'`,
})
const structuredPlanLogicUrl = transpileFile(join(srcDir, 'terminal', 'structuredPlanLogic.ts'))
const codexPermLogicUrl = transpileFile(join(srcDir, 'terminal', 'codexPermLogic.ts'), {
  "'./sendText'": `'${sendTextUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})
const opencodePermLogicUrl = transpileFile(join(srcDir, 'terminal', 'opencodePermLogic.ts'), {
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})
const codexPermCardUrl = transpileFile(join(srcDir, 'terminal', 'codexPermCard.tsx'), {
  "'../api'": `'${apiStubUrl}'`,
  "'../i18n'": `'${i18nUrl}'`,
  "'./approvalReceiptLogic'": `'${approvalReceiptLogicUrl}'`,
  "'./askText'": `'${askTextUrl}'`,
  "'./pushEventsLogic'": `'${pushEventsLogicUrl}'`,
  "'./askCard'": `'${ownBoxUrl}'`,
  "'./codexPermLogic'": `'${codexPermLogicUrl}'`,
  "'./sendText'": `'${sendTextUrl}'`,
  "'./showTerminal'": `'${showTerminalUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})
const opencodePermCardUrl = transpileFile(join(srcDir, 'terminal', 'opencodePermCard.tsx'), {
  "'../api'": `'${apiStubUrl}'`,
  "'../i18n'": `'${i18nUrl}'`,
  "'./approvalReceiptLogic'": `'${approvalReceiptLogicUrl}'`,
  "'./askText'": `'${askTextUrl}'`,
  "'./pushEventsLogic'": `'${pushEventsLogicUrl}'`,
  "'./opencodePermLogic'": `'${opencodePermLogicUrl}'`,
  "'./sendText'": `'${sendTextUrl}'`,
  "'./showTerminal'": `'${showTerminalUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})
const devinPermLogicUrl = transpileFile(join(srcDir, 'terminal', 'devinPermLogic.ts'), {
  "'../i18n'": `'${i18nUrl}'`,
  "'./approvalReceiptLogic'": `'${approvalReceiptLogicUrl}'`,
})
const devinPermCardUrl = transpileFile(join(srcDir, 'terminal', 'devinPermCard.tsx'), {
  "'../api'": `'${apiStubUrl}'`,
  "'../i18n'": `'${i18nUrl}'`,
  "'./approvalReceiptLogic'": `'${approvalReceiptLogicUrl}'`,
  "'./askText'": `'${askTextUrl}'`,
  "'./devinPermLogic'": `'${devinPermLogicUrl}'`,
  "'./pushEventsLogic'": `'${pushEventsLogicUrl}'`,
  "'./sendText'": `'${sendTextUrl}'`,
  "'./showTerminal'": `'${showTerminalUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})
const agyAcpPermStubUrl = `data:text/javascript;base64,${Buffer.from(
  'export const AgyAcpPermissionCard = () => null;\nexport const isAgyAcpPermissionRequest = () => false;\n',
).toString('base64')}`
const structuredPermCardUrl = transpileFile(join(srcDir, 'terminal', 'structuredPermCard.tsx'), {
  "'../api'": `'${apiStubUrl}'`,
  "'../i18n'": `'${i18nUrl}'`,
  "'./agyAcpPermCard'": `'${agyAcpPermStubUrl}'`,
  "'./agyAcpPermLogic'": `'${agyAcpPermStubUrl}'`,
  "'./approvalReceiptLogic'": `'${approvalReceiptLogicUrl}'`,
  "'./askText'": `'${askTextUrl}'`,
  "'./pushEventsLogic'": `'${pushEventsLogicUrl}'`,
  "'./askCard'": `'${ownBoxUrl}'`,
  "'./codexPermCard'": `'${codexPermCardUrl}'`,
  "'./codexPermLogic'": `'${codexPermLogicUrl}'`,
  "'./devinPermCard'": `'${devinPermCardUrl}'`,
  "'./devinPermLogic'": `'${devinPermLogicUrl}'`,
  "'./opencodePermCard'": `'${opencodePermCardUrl}'`,
  "'./opencodePermLogic'": `'${opencodePermLogicUrl}'`,
  "'./sendText'": `'${sendTextUrl}'`,
  "'./structuredPlanCard'": `'${structuredPlanCardUrl}'`,
  "'./structuredPlanLogic'": `'${structuredPlanLogicUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})

const structuredPermLogic = await import(structuredPermLogicUrl)
const { StructuredPermissionStack, ApprovalStatusRow, outcomeTextFor, useActivePermissionOutcome } = await import(structuredPermCardUrl)

function makeRequestFor(kind, id, extra = {}) {
  const now = Date.now()
  if (kind === 'claude') {
    return {
      id,
      agent_kind: 'claude',
      tool_name: 'Bash',
      tool_input: { command: `echo ${id}` },
      created_at_ms: now,
      expires_at_ms: 0,
      ...extra,
    }
  }
  if (kind === 'codex') {
    return {
      id,
      agent_kind: 'codex',
      tool_name: 'codex.command',
      tool_input: {
        command: `echo ${id}`,
        cwd: '/home/dev/sample-project',
        available_decisions: ['accept', 'decline'],
      },
      created_at_ms: now,
      expires_at_ms: 0,
      ...extra,
    }
  }
  return {
    id,
    agent_kind: 'opencode',
    kind: 'permission',
    tool_name: 'shell',
    tool_input: {
      permission: 'bash',
      patterns: [`echo ${id}`],
      metadata: { command: `echo ${id}` },
    },
    created_at_ms: now,
    expires_at_ms: 0,
    ...extra,
  }
}

function findPrimaryApproveButton(tree, kind) {
  const buttons = collectNodes(tree, (n) => n.type === 'button' && !n.props?.disabled)
  if (kind === 'claude') return buttons.find((b) => /allow/i.test(textOf(b)) && !/deny/i.test(textOf(b)))
  return buttons.find((b) => typeof b.props?.className === 'string' && b.props.className.includes('convo-ask-opt'))
}

function makeMatchingReceipt(id, agentSession) {
  return {
    id: 601,
    session_id: 'sess-sample',
    pane: '%0',
    agent_session: agentSession,
    instance_id: id,
    tool_name: 'Bash',
    verdict: 'allowed',
    choice_label: 'Allowed',
    actor_source: 'rpc',
    username: 'alice',
    created_at: Date.now(),
  }
}

// ============================================================================
// Item 1 (P2): Claude subagent approval with 10s countdown — early push receipt
// arrives while HTTP is in flight and list shrinks [x, y] -> [x]; then HTTP
// returns success and parent unmounts card. Advancing clock 10.6s MUST NOT
// fire a second onDone('timeout') or leave any leaked interval!
// ============================================================================
await withFakeClock(1_700_000_000_000, async () => {
  stateful.reset()
  let resolveRPC
  globalThis.__ROUND6_API_HANDLER__ = () =>
    new Promise((resolve) => {
      resolveRPC = resolve
    })

  const now = Date.now()
  const reqX = makeRequestFor('claude', 'req-sub-x', {
    agent_id: 'subagent-1',
    expires_at_ms: now + 10_000,
    remaining_ms: 10_000,
  })
  const reqY = makeRequestFor('claude', 'req-sub-y')
  const pushRec = makeMatchingReceipt('req-sub-x', 'sid-alpha')
  const doneCalls = []
  const receiptCalls = []

  // Step 1: Mount [x, y] with v1 callbacks and click Allow on x (HTTP pending).
  const t0 = stateful.mountAndRender(
    stateful.ReactShim.createElement(StructuredPermissionStack, {
      sessionId: 'sess-sample',
      pane: '%0',
      agentSession: 'sid-alpha',
      requests: [reqX, reqY],
      receipts: [],
      onDone: (id, by) => doneCalls.push({ id, by, closure: 'v1' }),
      onReceiptConfirmed: (rec) => receiptCalls.push({ id: rec.instance_id, closure: 'v1' }),
    }),
  )
  assert.equal(activeIntervalCount(), 1, 'Item 1: subagent countdown interval must be active before resolution')
  const btn = findPrimaryApproveButton(t0, 'claude')
  assert.ok(btn, 'Item 1: expected Allow button on subagent x')
  btn.props.onClick()
  assert.ok(typeof resolveRPC === 'function', 'Item 1: RPC must be in flight')

  // Step 2: List shrinks to [x] AND matching push receipt arrives BEFORE HTTP response,
  // with NEW v2 callback closures!
  stateful.mountAndRender(
    stateful.ReactShim.createElement(StructuredPermissionStack, {
      sessionId: 'sess-sample',
      pane: '%0',
      agentSession: 'sid-alpha',
      requests: [reqX],
      receipts: [pushRec],
      onDone: (id, by) => doneCalls.push({ id, by, closure: 'v2' }),
      onReceiptConfirmed: (rec) => receiptCalls.push({ id: rec.instance_id, closure: 'v2' }),
    }),
  )
  assert.equal(
    activeIntervalCount(),
    0,
    'Item 1: matching push receipt must stop subagent countdown interval immediately',
  )

  // Step 3: HTTP response resolves with matching receipt.
  resolveRPC({ ok: true, id: 'req-sub-x', resolved_by: 'corral', receipt: pushRec })
  await new Promise((r) => setImmediate(r))

  assert.equal(doneCalls.length, 1, 'Item 1: onDone must fire once on HTTP success')
  assert.deepEqual(doneCalls[0], { id: 'req-sub-x', by: 'corral', closure: 'v2' }, 'Item 1: must use latest v2 closure')
  assert.equal(receiptCalls.length, 1, 'Item 1: onReceiptConfirmed must fire once')
  assert.equal(receiptCalls[0].closure, 'v2', 'Item 1: onReceiptConfirmed must use latest v2 closure')

  // Step 4: Parent removes card (unmount) and clock advances 10.6s past original deadline.
  stateful.unmount()
  assert.equal(activeIntervalCount(), 0, 'Item 1: zero intervals may remain after unmount')
  advanceFakeClock(10_600)
  assert.equal(
    doneCalls.length,
    1,
    `Item 1: advancing 10.6s after unmount must NOT fire second timeout callback (got ${JSON.stringify(doneCalls)})`,
  )
})

// ============================================================================
// Item 2 (P2): Early push receipt arrives BEFORE HTTP response while list
// shrinks [x, y] -> [x] and parent supplies NEW v2 callback closures.
// ALL THREE card kinds (claude, codex, opencode) MUST call BOTH onDone and
// onReceiptConfirmed once using the NEW v2 closure!
// ============================================================================
for (const kind of ['claude', 'codex', 'opencode']) {
  stateful.reset()
  let resolveRPC
  globalThis.__ROUND6_API_HANDLER__ = () =>
    new Promise((resolve) => {
      resolveRPC = resolve
    })

  const reqX = makeRequestFor(kind, 'req-push-x')
  const reqY = makeRequestFor(kind, 'req-push-y')
  const pushRec = makeMatchingReceipt('req-push-x', 'sid-alpha')
  const doneCalls = []
  const receiptCalls = []

  // Step 1: Render [x, y] with v1 closures and click primary approve on x.
  const t0 = stateful.mountAndRender(
    stateful.ReactShim.createElement(StructuredPermissionStack, {
      sessionId: 'sess-sample',
      pane: '%0',
      agentSession: 'sid-alpha',
      requests: [reqX, reqY],
      receipts: [],
      onDone: (id, by) => doneCalls.push({ id, by, closure: 'v1' }),
      onReceiptConfirmed: (rec) => receiptCalls.push({ id: rec.instance_id, closure: 'v1' }),
    }),
  )
  const btn = findPrimaryApproveButton(t0, kind)
  assert.ok(btn, `Item 2 (${kind}): expected approve button`)
  btn.props.onClick()
  assert.ok(typeof resolveRPC === 'function', `Item 2 (${kind}): RPC must start`)

  // Step 2: List shrinks to [x], matching push arrives early, AND parent passes NEW v2 closures!
  stateful.mountAndRender(
    stateful.ReactShim.createElement(StructuredPermissionStack, {
      sessionId: 'sess-sample',
      pane: '%0',
      agentSession: 'sid-alpha',
      requests: [reqX],
      receipts: [pushRec],
      onDone: (id, by) => doneCalls.push({ id, by, closure: 'v2' }),
      onReceiptConfirmed: (rec) => receiptCalls.push({ id: rec.instance_id, closure: 'v2' }),
    }),
  )

  // Step 3: HTTP response returns success with matching receipt.
  resolveRPC({ ok: true, id: 'req-push-x', resolved_by: 'corral', receipt: pushRec })
  await new Promise((r) => setImmediate(r))

  assert.equal(
    doneCalls.length,
    1,
    `Item 2 (${kind}): onDone must fire once even when push receipt arrived before HTTP response (got ${doneCalls.length})`,
  )
  assert.equal(
    doneCalls[0].closure,
    'v2',
    `Item 2 (${kind}): onDone must invoke NEW v2 closure, not stale v1`,
  )
  assert.equal(
    receiptCalls.length,
    1,
    `Item 2 (${kind}): onReceiptConfirmed must fire once even when push arrived early (got ${receiptCalls.length})`,
  )
  assert.equal(
    receiptCalls[0].closure,
    'v2',
    `Item 2 (${kind}): onReceiptConfirmed must invoke NEW v2 closure, not stale v1`,
  )
}

// ============================================================================
// Item 3 (P2): Switching away to session B and back to session A within 25s
// MUST keep a previously hidden permission_outcome hidden across BOTH
// conversation.ts (useConversation + kept hydration) AND useActivePermissionOutcome!
// ============================================================================
{
  const convoSrc = readFileSync(join(srcDir, 'terminal', 'conversation.ts'), 'utf8')
  const rememberStart = convoSrc.indexOf('function remember(')
  const rememberEnd = convoSrc.indexOf('\n// Kept data is', rememberStart)
  const fromKeptStart = convoSrc.indexOf('function convoFromKept(')
  const hookStart = convoSrc.indexOf('export function useConversation(')
  const hookEnd = convoSrc.indexOf('\nexport ', hookStart + 1)
  assert.ok(fromKeptStart >= 0 && hookStart > fromKeptStart && hookEnd > hookStart, 'Item 3: locate convoFromKept & useConversation')

  const keptSlice = ts.transpileModule(convoSrc.slice(fromKeptStart, hookStart), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const hookSlice = ts.transpileModule(
    convoSrc.slice(hookStart, hookEnd > hookStart ? hookEnd : convoSrc.length).replace(/^export /, ''),
    { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
  ).outputText

  const keptMap = new Map()
  let pendingReads = []
  let clock = 1_700_000_500_000
  const envBase = {
    window: { setTimeout: fakeSetTimeout, clearTimeout: fakeClearTimeout },
    document: { hidden: false, visibilityState: 'visible', addEventListener: () => {}, removeEventListener: () => {} },
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
    Date: { now: () => clock },
    useState: stateful.ReactShim.useState,
    useRef: stateful.ReactShim.useRef,
    useEffect: stateful.ReactShim.useEffect,
    useCallback: stateful.ReactShim.useCallback,
    useMemo: stateful.ReactShim.useMemo,
    keyOf: (sid, pane) => `${sid}:${pane ?? ''}`,
    kept: keptMap,
    knownSession: () => undefined,
    watchPushHosts: () => () => {},
    POLL: 2000,
    CONVO_POLL_COVERED: 5000,
    RETRY: 5000,
    MAX: 6000,
    initial: (of) => ({ of, entries: [], status: 'loading' }),
    isPushHostCovered: () => false,
    currentHerdrSnapshot: () => undefined,
    shouldKeepReadForSidebar: () => true,
    nextConvoReadAt: ({ now }) => now,
    convoNonePollDelay: () => 2000,
    nextPermRequests: () => undefined,
    resolveActivePermissionOutcome: structuredPermLogic.resolveActivePermissionOutcome,
    latestConvoEntryMs: structuredPermLogic.latestConvoEntryMs,
    dismissedOutcomeSetForKey: () => new Set(),
    sameBind: (a, b) => a === b,
    sameMeta: () => true,
    cmdsOf: () => undefined,
    nextConvoPeers: () => undefined,
    onPushConvo: () => () => {},
    onPushStateChange: () => () => {},
    api: (_method, url) =>
      new Promise((resolve, reject) => {
        pendingReads.push({ url, resolve, reject })
      }),
    ApiError: class extends Error {},
    isPaneOwnershipErrorCode: () => false,
    readSessionsNow: () => {},
    triggerCorraldHintsCheck: () => {},
    matchesConvoHint: () => false,
    convoNextPollDelay: () => 2000,
    shouldCarryConvo: () => false,
    authGen: () => 1,
    remember: (key, gen, rev, byseq, a) => {
      keptMap.set(key, { gen, rev, byseq: new Map(byseq), a, at: clock })
    },
  }

  const convoFromKept = new Function('env', `with (env) {\n${keptSlice}\nreturn convoFromKept;\n}`)(envBase)
  envBase.convoFromKept = convoFromKept
  const useConversation = new Function('env', `with (env) {\n${hookSlice}\nreturn useConversation;\n}`)(envBase)

  let lastConvo = null
  function ConvoHarness({ sid, pane }) {
    lastConvo = useConversation(sid, true, pane)
    return null
  }

  await withFakeClock(clock, async () => {
    stateful.reset()
    keptMap.clear()
    pendingReads = []
    structuredPermLogic.clearDismissedPermissionOutcomes?.()

    const outcomeT = clock - 1000
    const outcome = { id: 'req-switch-x', tool_name: 'Bash', reason: 'corral', at_ms: outcomeT }
    const makeRes = (agentStatus) => ({
      available: true,
      gen: 1,
      rev: 1,
      entries: [],
      agent_status: agentStatus,
      permission_outcome: outcome,
    })

    // 1. Mount session A -> first idle poll shows outcome.
    stateful.mountAndRender(stateful.ReactShim.createElement(ConvoHarness, { key: 'A1', sid: 'sess-A', pane: '%0' }))
    assert.equal(pendingReads.length, 1, 'Item 3: initial poll must start')
    pendingReads.shift().resolve(makeRes('idle'))
    await new Promise((r) => setImmediate(r))
    assert.equal(lastConvo.permissionOutcome?.id, 'req-switch-x', 'Item 3: step 1 idle shows outcome')

    // 2. Next poll reports busy -> hides outcome.
    clock += 2000
    advanceFakeClock(2100)
    assert.equal(pendingReads.length, 1, 'Item 3: poll 2 must start')
    pendingReads.shift().resolve(makeRes('busy'))
    await new Promise((r) => setImmediate(r))
    assert.equal(lastConvo.permissionOutcome, undefined, 'Item 3: step 2 busy hides outcome')

    // 3. Next poll returns to idle within 25s -> stays hidden.
    clock += 2000
    advanceFakeClock(2100)
    assert.equal(pendingReads.length, 1, 'Item 3: poll 3 must start')
    pendingReads.shift().resolve(makeRes('idle'))
    await new Promise((r) => setImmediate(r))
    assert.equal(lastConvo.permissionOutcome, undefined, 'Item 3: step 3 idle stays hidden')

    // 4. Switch to session B, then switch BACK to session A (remounting useConversation & hydrating from kept)!
    stateful.mountAndRender(stateful.ReactShim.createElement(ConvoHarness, { key: 'B1', sid: 'sess-B', pane: '%1' }))
    pendingReads = []
    clock += 2000
    stateful.mountAndRender(stateful.ReactShim.createElement(ConvoHarness, { key: 'A2', sid: 'sess-A', pane: '%0' }))
    assert.equal(
      lastConvo.permissionOutcome,
      undefined,
      'Item 3: step 4 switching away and back MUST keep outcome hidden on kept hydration',
    )

    // 5. Next idle poll after switching back -> MUST STILL stay hidden!
    assert.equal(pendingReads.length, 1, 'Item 3: remounted session A must start poll')
    pendingReads.shift().resolve(makeRes('idle'))
    await new Promise((r) => setImmediate(r))
    assert.equal(
      lastConvo.permissionOutcome,
      undefined,
      'Item 3: step 5 next idle poll after switching back MUST STILL keep outcome hidden',
    )

    // 6. Also test useActivePermissionOutcome across switch A -> B -> A within 25s!
    function OutcomeHost({ outcome: out, agentRunning, resetKey }) {
      const active = useActivePermissionOutcome(out, { latestEntryMs: outcomeT - 1000, agentRunning, resetKey })
      if (!active) return null
      return stateful.ReactShim.createElement(ApprovalStatusRow, { text: outcomeTextFor(active) })
    }
    stateful.reset()
    structuredPermLogic.clearDismissedPermissionOutcomes?.()
    const out2 = { id: 'req-switch-hook', tool_name: 'Bash', reason: 'corral', at_ms: clock - 1000 }
    stateful.mountAndRender(
      stateful.ReactShim.createElement(OutcomeHost, { outcome: out2, agentRunning: false, resetKey: 'sess-A:%0' }),
    )
    assert.ok(textOf(stateful.getTree()).includes('permHook.answeredHere'), 'Item 3 (hook): shows initially')
    stateful.mountAndRender(
      stateful.ReactShim.createElement(OutcomeHost, { outcome: out2, agentRunning: true, resetKey: 'sess-A:%0' }),
    )
    assert.equal(textOf(stateful.getTree()).trim(), '', 'Item 3 (hook): hides on busy')
    // Switch away to B, then back to A (still idle, within 25s).
    stateful.mountAndRender(
      stateful.ReactShim.createElement(OutcomeHost, { outcome: undefined, agentRunning: false, resetKey: 'sess-B:%1' }),
    )
    stateful.mountAndRender(
      stateful.ReactShim.createElement(OutcomeHost, { outcome: out2, agentRunning: false, resetKey: 'sess-A:%0' }),
    )
    assert.equal(
      textOf(stateful.getTree()).trim(),
      '',
      'Item 3 (hook): switching A -> B -> A within 25s MUST keep outcome hidden',
    )
    // Clearing dismissed outcomes on logout resets state cleanly.
    structuredPermLogic.clearDismissedPermissionOutcomes()
    stateful.mountAndRender(
      stateful.ReactShim.createElement(OutcomeHost, { outcome: out2, agentRunning: false, resetKey: 'sess-A:%0' }),
    )
    assert.ok(
      textOf(stateful.getTree()).includes('permHook.answeredHere'),
      'Item 3 (hook): clearDismissedPermissionOutcomes resets state cleanly on logout',
    )
  })
}

stateful.reset()
console.log('test-round6-receipts.mjs: all assertions passed')
