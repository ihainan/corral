import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const srcDir = join(here, '..', 'src')

// Controllable fake clock + timer queue (used by Item 7B to prove that the
// expiry timers themselves trigger re-renders without external polling).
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
  if (clockMode !== 'fake') return setInterval(fn, delay)
  const id = nextTimerId++
  const ms = Math.max(1, Number(delay) || 1)
  fakeTimers.set(id, { id, fn, at: fakeNowMs + ms, interval: ms })
  return id
}
function fakeClearInterval(id) {
  if (clockMode !== 'fake') return clearInterval(id)
  fakeTimers.delete(id)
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
  const run = () => {
    try {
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
    } catch (e) {
      fakeTimers.clear()
      clockMode = 'real'
      throw e
    }
  }
  return run()
}

globalThis.window = {
  setTimeout: fakeSetTimeout,
  clearTimeout: fakeClearTimeout,
  setInterval: fakeSetInterval,
  clearInterval: fakeClearInterval,
}
globalThis.document = { visibilityState: 'visible', hidden: false }

// Reactive stateful React runtime: reconciles by (parentPath, componentType, key),
// runs effect cleanups on unmount, AND automatically re-renders the mounted root
// whenever any state setter updates a value (essential for Item 7B fake-clock tests).
function createReactiveReactRuntime() {
  const instances = new Map()
  let currentInst = null
  let rootElement = null
  let currentTree = null
  let renderCount = 0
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
    if (!rootElement) return currentTree
    if (rendering) {
      pendingRerender = true
      return currentTree
    }
    do {
      pendingRerender = false
      rendering = true
      renderCount++
      const seen = new Set()
      const effectsToRun = []
      try {
        currentTree = renderNode(rootElement, 'root', seen, effectsToRun)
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
        inst = { id: instId, type: node.type, hooks: [], effects: [], pendingEffects: [], hookIdx: 0 }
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
    getTree() {
      return currentTree
    },
    getRenderCount() {
      return renderCount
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
      renderCount = 0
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
globalThis.__ROUND5_REACT__ = stateful.ReactShim

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(`
const R = globalThis.__ROUND5_REACT__;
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
const R = globalThis.__ROUND5_REACT__;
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

globalThis.__ROUND5_API_HANDLER__ = async () => {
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
  return globalThis.__ROUND5_API_HANDLER__(method, path, body);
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
const ownBoxUrl = makeStubUrl(`
const R = globalThis.__ROUND5_REACT__;
export function OwnBox() { return R.createElement('div', { className: 'own-box-stub' }); }
`)
const showTerminalUrl = makeStubUrl(`export const ShowTerminal = {};`)
const structuredPlanCardUrl = makeStubUrl(`
const R = globalThis.__ROUND5_REACT__;
export function StructuredPlanCard() { return R.createElement('div', { className: 'plan-card-stub' }); }
`)
const sendTextUrl = transpileFile(join(srcDir, 'terminal', 'sendText.ts'))
const askTextUrl = makeStubUrl(`export function choiceText(s) { return { text: s }; }`)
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

const { ApiError } = await import(apiStubUrl)
const structuredPermLogic = await import(structuredPermLogicUrl)
const { StructuredPermissionCard, StructuredPermissionStack, ApprovalStatusRow, outcomeTextFor, useActivePermissionOutcome } = await import(structuredPermCardUrl)

function makeRequestFor(kind, id) {
  const now = Date.now()
  if (kind === 'claude') {
    return {
      id,
      agent_kind: 'claude',
      tool_name: 'Bash',
      tool_input: { command: `echo ${id}` },
      created_at_ms: now,
      expires_at_ms: 0,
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
  }
}

function findPrimaryApproveButton(tree, kind) {
  const buttons = collectNodes(tree, (n) => n.type === 'button' && !n.props?.disabled)
  if (kind === 'claude') return buttons.find((b) => /allow/i.test(textOf(b)) && !/deny/i.test(textOf(b)))
  return buttons.find((b) => typeof b.props?.className === 'string' && b.props.className.includes('convo-ask-opt'))
}

function makeMatchingReceipt(id, agentSession) {
  return {
    id: 501,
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
// Item 1 (P2): Changing card count ([x, y] -> [x] or [x] -> [x, y]) within the
// same session must NOT unmount x or drop its in-flight RPC onDone / receipt.
// Tests all 3 card kinds, both with receipt (switch ON) and without (switch OFF).
// ============================================================================
for (const kind of ['claude', 'codex', 'opencode']) {
  for (const withReceipt of [true, false]) {
    for (const scenario of ['unchanged', 'shrink_xy_to_x', 'grow_x_to_xy']) {
      stateful.reset()
      let resolveRPC
      globalThis.__ROUND5_API_HANDLER__ = () =>
        new Promise((resolve) => {
          resolveRPC = resolve
        })

      const reqX = makeRequestFor(kind, 'req-x')
      const reqY = makeRequestFor(kind, 'req-y')
      const doneCalls = []
      const receiptCalls = []
      const renderStack = (requests) =>
        stateful.mountAndRender(
          stateful.ReactShim.createElement(StructuredPermissionStack, {
            sessionId: 'sess-sample',
            pane: '%0',
            agentSession: 'sid-alpha',
            requests,
            receipts: [],
            onDone: (id, by) => doneCalls.push({ id, by }),
            onReceiptConfirmed: (rec) => receiptCalls.push(rec),
          }),
        )

      const initialReqs = scenario === 'grow_x_to_xy' ? [reqX] : [reqX, reqY]
      const t0 = renderStack(initialReqs)
      const btn = findPrimaryApproveButton(t0, kind)
      assert.ok(btn, `Item 1 (${kind}, receipt=${withReceipt}, ${scenario}): expected primary approve button`)
      btn.props.onClick()
      assert.ok(typeof resolveRPC === 'function', `Item 1 (${kind}, ${scenario}): RPC must start immediately`)

      // Mutate sibling card count while x's RPC is still in flight!
      const nextReqs =
        scenario === 'shrink_xy_to_x' ? [reqX] : scenario === 'grow_x_to_xy' ? [reqX, reqY] : initialReqs
      renderStack(nextReqs)

      // Now x's RPC resolves!
      resolveRPC({
        ok: true,
        id: 'req-x',
        resolved_by: 'corral',
        ...(withReceipt ? { receipt: makeMatchingReceipt('req-x', 'sid-alpha') } : {}),
      })
      await new Promise((r) => setImmediate(r))

      assert.equal(
        doneCalls.length,
        1,
        `Item 1 (${kind}, receipt=${withReceipt}, ${scenario}): onDone must fire exactly once (got ${doneCalls.length})`,
      )
      assert.equal(doneCalls[0].id, 'req-x')
      assert.equal(
        receiptCalls.length,
        withReceipt ? 1 : 0,
        `Item 1 (${kind}, receipt=${withReceipt}, ${scenario}): onReceiptConfirmed count mismatch`,
      )

      // x must no longer be clickable in the updated tree.
      const treeAfter = stateful.getTree()
      if (scenario === 'shrink_xy_to_x') {
        const remainingBtns = collectNodes(treeAfter, (n) => n.type === 'button')
        assert.equal(
          remainingBtns.length,
          0,
          `Item 1 (${kind}, receipt=${withReceipt}, ${scenario}): resolved card x must not remain clickable`,
        )
      }
    }
  }
}

// ============================================================================
// Item 5 (P2): Independent background tasks (`running`) must NOT hide a fresh
// permission_outcome when foreground `agent_status` is "waiting" or "idle".
// Directly executes production `convoFromKept` from `conversation.ts`.
// ============================================================================
{
  const convoSrc = readFileSync(join(srcDir, 'terminal', 'conversation.ts'), 'utf8')
  const start = convoSrc.indexOf('function convoFromKept(')
  const end = convoSrc.indexOf('\nexport function useConversation(', start)
  assert.ok(start >= 0 && end > start, 'Item 5: must locate convoFromKept in conversation.ts')
  const fnJs = ts.transpileModule(convoSrc.slice(start, end), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText

  const convoFromKept = new Function(
    'env',
    `with (env) {\n${fnJs}\nreturn convoFromKept;\n}`,
  )({
    Date,
    MAX: 6000,
    initial: (of) => ({ of, entries: [], status: 'loading' }),
    cmdsOf: () => undefined,
    nextPermRequests: () => undefined,
    nextConvoPeers: () => undefined,
    latestConvoEntryMs: structuredPermLogic.latestConvoEntryMs,
    resolveActivePermissionOutcome: structuredPermLogic.resolveActivePermissionOutcome,
    dismissedOutcomeSetForKey: () => new Set(),
  })

  const now = Date.now()
  const T = now - 1000
  const makeKept = (running, agentStatus = 'waiting') => ({
    gen: 1,
    rev: 1,
    at: now,
    byseq: new Map(),
    a: {
      available: true,
      agent_status: agentStatus,
      running,
      permission_outcome: { id: 'req-bg-1', tool_name: 'Bash', reason: 'timeout', at_ms: T },
      entries: [],
    },
  })

  const withoutBg = convoFromKept('s1:%0', makeKept([]))
  assert.equal(withoutBg.permissionOutcome?.reason, 'timeout', 'Item 5: baseline without running keeps timeout outcome')

  const withBg = convoFromKept('s1:%0', makeKept([{ id: 'b', kind: 'cmd', what: 'sleep 600', ts: T - 60_000 }]))
  assert.equal(
    withBg.permissionOutcome?.reason,
    'timeout',
    'Item 5: independent background running task MUST NOT hide fresh permission_outcome while agent_status is waiting',
  )

  const busyFg = convoFromKept('s1:%0', makeKept([], 'busy'))
  assert.equal(busyFg.permissionOutcome, undefined, 'Item 5: foreground agent_status=busy MUST hide permission_outcome')

  // Also ensure AgentsChat.tsx does not include convo.running in agentRunningForOutcome.
  const chatSrc = readFileSync(join(srcDir, 'pages', 'AgentsChat.tsx'), 'utf8')
  const runLine = chatSrc.split('\n').find((l) => l.includes('const agentRunningForOutcome ='))
  assert.ok(runLine, 'Item 5: must locate agentRunningForOutcome in AgentsChat.tsx')
  assert.ok(
    !runLine.includes('convo.running'),
    `Item 5: AgentsChat agentRunningForOutcome must NOT check convo.running, got: ${runLine}`,
  )
}

// ============================================================================
// Item 7A: Monotonic hiding — once an outcome is hidden (due to running state,
// new message, or TTL), transitioning busy -> idle within 25s MUST NOT cause
// the same (id, at_ms) outcome to reappear.
// ============================================================================
{
  const { resolveActivePermissionOutcome, permissionOutcomeKey } = structuredPermLogic
  assert.equal(typeof permissionOutcomeKey, 'function', 'Item 7A: permissionOutcomeKey must be exported')

  const baseMs = 1_700_000_000_000
  const outcomeA = { id: 'req-mono-1', tool_name: 'Bash', reason: 'corral', at_ms: baseMs }
  const dismissed = new Set()

  // Poll 1: idle at T+1s -> visible.
  const p1 = resolveActivePermissionOutcome(
    undefined,
    outcomeA,
    { nowMs: baseMs + 1_000, latestEntryMs: baseMs - 500, agentRunning: false },
    dismissed,
  )
  assert.equal(p1?.id, 'req-mono-1', 'Item 7A: fresh outcome starts visible')

  // Poll 2: agent enters busy at T+2s -> hidden and latched in dismissed set.
  const p2 = resolveActivePermissionOutcome(
    p1,
    outcomeA,
    { nowMs: baseMs + 2_000, latestEntryMs: baseMs - 500, agentRunning: true },
    dismissed,
  )
  assert.equal(p2, undefined, 'Item 7A: busy hides outcome')

  // Poll 3: agent returns to idle at T+5s (still within 25s, no newer message) -> MUST STAY HIDDEN!
  const p3 = resolveActivePermissionOutcome(
    p2,
    outcomeA,
    { nowMs: baseMs + 5_000, latestEntryMs: baseMs - 500, agentRunning: false },
    dismissed,
  )
  assert.equal(
    p3,
    undefined,
    'Item 7A: same (id, at_ms) outcome MUST NOT reappear when agent returns from busy to idle within 25s',
  )

  // Poll 4: a NEW outcome (different id or newer at_ms) IS visible.
  const outcomeB = { id: 'req-mono-1', tool_name: 'Bash', reason: 'corral', at_ms: baseMs + 6_000 }
  const p4 = resolveActivePermissionOutcome(
    p3,
    outcomeB,
    { nowMs: baseMs + 7_000, latestEntryMs: baseMs - 500, agentRunning: false },
    dismissed,
  )
  assert.equal(p4?.at_ms, baseMs + 6_000, 'Item 7A: newer outcome with different at_ms must still show')

  // Card-local resolvedStatus must also hide monotonically across busy -> idle!
  for (const kind of ['claude', 'codex', 'opencode']) {
    stateful.reset()
    globalThis.__ROUND5_API_HANDLER__ = async () => ({ ok: true, id: `mono-${kind}`, resolved_by: 'corral' })
    const req = makeRequestFor(kind, `mono-${kind}`)
    const render = (agentRunning) =>
      stateful.mountAndRender(
        stateful.ReactShim.createElement(StructuredPermissionStack, {
          sessionId: 'sess-sample',
          pane: '%0',
          agentSession: 'sid-alpha',
          requests: [req],
          receipts: [],
          latestEntryMs: Date.now() - 5_000,
          agentRunning,
        }),
      )
    const t0 = render(false)
    const btn = findPrimaryApproveButton(t0, kind)
    assert.ok(btn, `Item 7A (${kind}): expected approve button`)
    btn.props.onClick()
    await new Promise((r) => setImmediate(r))
    assert.ok(
      collectNodes(stateful.getTree(), (n) => typeof n.props?.className === 'string' && n.props.className.split(/\s+/).includes('convo-ask-receipt')).length > 0,
      `Item 7A (${kind}): resolved status must show before running`,
    )
    // Enter running -> hides.
    render(true)
    assert.equal(textOf(stateful.getTree()).trim(), '', `Item 7A (${kind}): running must hide local resolvedStatus`)
    // Return to idle within 25s -> MUST STAY HIDDEN!
    render(false)
    assert.equal(
      textOf(stateful.getTree()).trim(),
      '',
      `Item 7A (${kind}): returning busy -> idle within 25s MUST NOT resurrect local resolvedStatus`,
    )
  }
}

// ============================================================================
// Item 7B: Fake-clock timer expiry test for ALL 3 structured cards.
// Proves the component's own setTimeout triggers a reactive re-render and hides
// the status row at 25s WITHOUT any external re-render or server poll.
// Deleting any card's expiry timer MUST make this test FAIL.
// ============================================================================
for (const kind of ['claude', 'codex', 'opencode']) {
  await withFakeClock(1_700_000_000_000, async () => {
    stateful.reset()
    globalThis.__ROUND5_API_HANDLER__ = async () => ({ ok: true, id: `ttl-${kind}`, resolved_by: 'corral' })
    const req = makeRequestFor(kind, `ttl-${kind}`)

    const t0 = stateful.mountAndRender(
      stateful.ReactShim.createElement(StructuredPermissionStack, {
        sessionId: 'sess-sample',
        pane: '%0',
        agentSession: 'sid-alpha',
        requests: [req],
        receipts: [],
        latestEntryMs: Date.now() - 5_000,
        agentRunning: false,
      }),
    )
    const btn = findPrimaryApproveButton(t0, kind)
    assert.ok(btn, `Item 7B (${kind}): expected approve button`)
    btn.props.onClick()
    await new Promise((r) => setImmediate(r))

    const rowsBefore = collectNodes(
      stateful.getTree(),
      (n) => typeof n.props?.className === 'string' && n.props.className.split(/\s+/).includes('convo-ask-receipt'),
    )
    assert.equal(rowsBefore.length, 1, `Item 7B (${kind}): status row must be visible right after submit`)

    // Advance 24.9s -> still visible!
    advanceFakeClock(24_900)
    const rowsMid = collectNodes(
      stateful.getTree(),
      (n) => typeof n.props?.className === 'string' && n.props.className.split(/\s+/).includes('convo-ask-receipt'),
    )
    assert.equal(rowsMid.length, 1, `Item 7B (${kind}): status row must remain visible at 24.9s`)

    const rendersBeforeExpiry = stateful.getRenderCount()
    // Advance past 25s (+50ms timer slack) WITHOUT calling mountAndRender manually!
    const fired = advanceFakeClock(300)
    assert.ok(fired >= 1, `Item 7B (${kind}): expiry timer must fire at 25s`)
    assert.ok(
      stateful.getRenderCount() > rendersBeforeExpiry,
      `Item 7B (${kind}): expiry timer must trigger an automatic component re-render`,
    )
    assert.equal(
      textOf(stateful.getTree()).trim(),
      '',
      `Item 7B (${kind}): status row must auto-hide once expiry timer fires`,
    )
  })
}

// Item 7B (AgentsChat outcome timer + monotonic busy -> idle):
// Proves useActivePermissionOutcome's own 25s setTimeout auto-hides permissionOutcome
// without external re-render, and busy -> idle within 25s never resurrects it.
{
  function OutcomeHost({ outcome, latestEntryMs, agentRunning, resetKey }) {
    const active = useActivePermissionOutcome(outcome, { latestEntryMs, agentRunning, resetKey })
    if (!active) return null
    return stateful.ReactShim.createElement(ApprovalStatusRow, { text: outcomeTextFor(active) })
  }

  await withFakeClock(1_700_000_000_000, async () => {
    stateful.reset()
    const base = Date.now()
    const out = { id: 'out-ttl-1', tool_name: 'Bash', reason: 'corral', at_ms: base }
    stateful.mountAndRender(
      stateful.ReactShim.createElement(OutcomeHost, {
        outcome: out,
        latestEntryMs: base - 1000,
        agentRunning: false,
        resetKey: 's1:%0:sid-a',
      }),
    )
    assert.ok(textOf(stateful.getTree()).includes('permHook.answeredHere'), 'Item 7B (AgentsChat): outcome must show initially')
    advanceFakeClock(24_900)
    assert.ok(textOf(stateful.getTree()).includes('permHook.answeredHere'), 'Item 7B (AgentsChat): outcome must remain at 24.9s')
    const rendersBefore = stateful.getRenderCount()
    const fired = advanceFakeClock(300)
    assert.ok(fired >= 1, 'Item 7B (AgentsChat): expiry timer must fire at 25s')
    assert.ok(stateful.getRenderCount() > rendersBefore, 'Item 7B (AgentsChat): expiry timer must trigger re-render')
    assert.equal(textOf(stateful.getTree()).trim(), '', 'Item 7B (AgentsChat): outcome must auto-hide when timer fires')
  })

  await withFakeClock(1_700_000_100_000, async () => {
    stateful.reset()
    const base = Date.now()
    const out = { id: 'out-mono-1', tool_name: 'Bash', reason: 'corral', at_ms: base }
    const render = (running) =>
      stateful.mountAndRender(
        stateful.ReactShim.createElement(OutcomeHost, {
          outcome: out,
          latestEntryMs: base - 1000,
          agentRunning: running,
          resetKey: 's1:%0:sid-a',
        }),
      )
    render(false)
    assert.ok(textOf(stateful.getTree()).includes('permHook.answeredHere'), 'Item 7A (AgentsChat): outcome visible initially')
    advanceFakeClock(2_000)
    render(true)
    assert.equal(textOf(stateful.getTree()).trim(), '', 'Item 7A (AgentsChat): busy hides outcome')
    advanceFakeClock(3_000)
    render(false)
    assert.equal(textOf(stateful.getTree()).trim(), '', 'Item 7A (AgentsChat): returning busy -> idle within 25s must NOT resurrect outcome')
  })
}

// Item 7B (ReplyDialog.tsx InlineReply `sentAtMs` expiry timer + monotonic busy -> idle):
{
  const roLogicSrc = readFileSync(join(srcDir, 'terminal', 'readonlyApprovalLogic.ts'), 'utf8')
  const roLogicJs = ts.transpileModule(roLogicSrc, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const roLogicMod = { exports: {} }
  new Function('exports', 'module', roLogicJs)(roLogicMod.exports, roLogicMod)
  const { shouldShowReadonlyApproval, normalizeReadonlySummary } = roLogicMod.exports
  const roCardSrc = readFileSync(join(srcDir, 'terminal', 'ReadonlyApprovalCard.tsx'), 'utf8')
  const roCardStart = roCardSrc.indexOf('export function ReadonlyApprovalCard(')
  const roCardJs = ts.transpileModule(roCardSrc.slice(roCardStart).replace(/^export /, ''), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
  }).outputText
  const ReadonlyApprovalCard = new Function(
    'env',
    `with (env) {\n${roCardJs}\nreturn ReadonlyApprovalCard;\n}`,
  )({ React: stateful.ReactShim, t: (k) => k, agentName: (a) => a || 'Agent', normalizeReadonlySummary })

  const replySrc = readFileSync(join(srcDir, 'terminal', 'ReplyDialog.tsx'), 'utf8')
  const start = replySrc.indexOf('export function InlineReply(')
  assert.ok(start >= 0, 'Item 7B (ReplyDialog): must locate InlineReply in ReplyDialog.tsx')
  const fnJs = ts.transpileModule(replySrc.slice(start).replace(/^export /, ''), {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  }).outputText

  let triggerSent = null
  const InlineReply = new Function(
    'env',
    `with (env) {\n${fnJs}\nreturn InlineReply;\n}`,
  )({
    shouldShowReadonlyApproval,
    ReadonlyApprovalCard,
    React: stateful.ReactShim,
    Fragment: stateful.ReactShim.Fragment,
    useState: stateful.ReactShim.useState,
    useRef: stateful.ReactShim.useRef,
    useEffect: stateful.ReactShim.useEffect,
    useLayoutEffect: stateful.ReactShim.useLayoutEffect,
    useContext: stateful.ReactShim.useContext,
    window: globalThis.window,
    document: globalThis.document,
    Date,
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
    useToast: () => () => {},
    ShowTerminal: {},
    isAskCooldownActive: () => false,
    useReply: (_target, opts) => {
      triggerSent = opts.onSent
      return {
        screen: { text: 'Allow bash?\n1. Yes\n2. No', digest: 'dig-reply-1' },
        setScreen: () => {},
        failed: false,
        reading: false,
        changed: '',
        notWaitingState: null,
        refusalCode: '',
        refusalRecorded: false,
        sendingKey: '',
        handleNotWaiting: async () => {},
        busy: false,
        inFlight: () => false,
        error: '',
        text: '',
        setText: () => {},
        clearIf: () => {},
        load: async () => {},
        send: async () => {},
        submit: () => {},
        opts: [{ key: '1', label: 'Yes' }],
      }
    },
    receiptMatchesActivePrompt: () => false,
    formatReceiptText: () => '',
    relTime: () => '',
    t: (k) => k,
    choiceText: (l) => ({ text: l }),
    ApprovalStatusRow,
    isLocalResolvedStatusActive: structuredPermLogic.isLocalResolvedStatusActive,
    PERM_OUTCOME_TTL_MS: structuredPermLogic.PERM_OUTCOME_TTL_MS,
    readAskScreen: () => ({ kind: 'unknown' }),
    screenCall: () => undefined,
    reviewAsDrawn: () => false,
    useFreshAsk: () => false,
    useDrive: () => ({ busy: false, inFlight: () => false, error: '', unsure: false, refusalCode: '' }),
    askOn: () => -1,
    askLead: () => undefined,
    asksFromScreen: () => false,
    planOn: () => false,
    promptBlock: () => null,
    codexAsk: () => null,
    codexMenu: () => null,
    devinAsk: () => null,
    agentName: () => 'Claude',
    resolveAuthoritativeCommand: () => ({ lines: null, fromLog: false }),
    question: () => 'Allow bash?',
    questionText: (q) => q,
    lasting: () => '',
    folds: () => false,
    screenColsOf: () => 80,
    promptRegionLines: (x) => x.split('\n'),
    isRefusalRecorded: () => false,
    isTouchOnly: false,
    shownLines: 40,
    escActionOf: () => 'cancel',
    escLabelKey: () => 'convo.pressEsc',
    escActionLabel: () => 'convo.pressEsc',
    useConfirm: () => ({ choose: () => {}, pending: null, cancel: () => {} }),
    useAnswerKeys: () => {},
    readNoticeDialog: () => false,
    reportScreenFallback: () => {},
    appendRefusalRecorded: (s) => s,
    AskPanel: () => null,
    ReviewPanel: () => null,
    PlanPanel: () => null,
    AmendBox: () => null,
    OwnBox: () => null,
    PanelWindow: () => null,
    AskHookHint: () => null,
    LoadError: () => null,
    Asked: () => null,
    ScreenText: () => null,
    RotateCw: () => null,
    ownWords: async () => {},
    permissionAmend: () => ({}),
    codexAnswerWith: async () => {},
    codexQuestionKey: () => null,
    codexOptions: () => [],
    isNonToolStartupMenu: () => false,
    terminalOnlyStartupReason: () => null,
    normalizeInlineText: (s) => s,
    isCorraldUnknownResult: () => false,
    isPaneOwnershipErrorCode: () => false,
    readSessionsNow: () => {},
    askRefusalText: () => '',
    ApiError,
    NotAsShown: class extends Error {},
    Filled: class extends Error {},
    MaybeSent: class extends Error {},
    CodexNotAsShown: class extends Error {},
    MaybeAnswered: class extends Error {},
    formatScreenSubagentHeading: () => '',
    isSolidPureRule: () => false,
    trimPlainLines: (x) => x,
    promptRegion: () => ({ lines: [], found: false }),
    dashedRule: () => false,
    choices: () => [],
    asksQuestion: () => false,
    textCols: (s) => s.length,
    foldCommandLines: (l) => ({ visible: l, folded: false, canCollapse: false, total: l.length }),
    keepReplyDraft: () => {},
    getReplyDraft: () => '',
    clearKeptScreen: () => {},
    noteKeptScreen: () => {},
    keepShown: (x) => x,
    steadily: (x) => x,
  })

  await withFakeClock(1_700_000_200_000, async () => {
    stateful.reset()
    const base = Date.now()
    stateful.mountAndRender(
      stateful.ReactShim.createElement(InlineReply, {
        target: { key: 't-reply-ttl', agent: 'claude' },
        latestEntryMs: base - 1000,
        agentRunning: false,
      }),
    )
    assert.equal(typeof triggerSent, 'function', 'Item 7B (ReplyDialog): useReply must receive onSent')
    triggerSent()
    assert.ok(textOf(stateful.getTree()).includes('convo.answeredHere'), 'Item 7B (ReplyDialog): answeredHere shows after send')
    advanceFakeClock(24_900)
    assert.ok(textOf(stateful.getTree()).includes('convo.answeredHere'), 'Item 7B (ReplyDialog): answeredHere stays visible at 24.9s')
    const rendersBefore = stateful.getRenderCount()
    const fired = advanceFakeClock(300)
    assert.ok(fired >= 1, 'Item 7B (ReplyDialog): expiry timer must fire at 25s')
    assert.ok(stateful.getRenderCount() > rendersBefore, 'Item 7B (ReplyDialog): expiry timer must trigger re-render')
    assert.equal(textOf(stateful.getTree()).trim(), '', 'Item 7B (ReplyDialog): answeredHere must auto-hide at 25s')
  })
}

// ============================================================================
// Item 8 (P3): Claude `already_resolved` (timeout / closed) must render as a
// card-inline warning status row (.convo-ask-receipt.is-warn + SVG icon), NOT
// a plain role="alert" error line.
// ============================================================================
for (const resolvedBy of ['timeout', 'closed']) {
  stateful.reset()
  const doneCalls = []
  globalThis.__ROUND5_API_HANDLER__ = async () => {
    throw new ApiError(409, 'already_resolved', 'already resolved', { resolved_by: resolvedBy })
  }
  const req = makeRequestFor('claude', `req-err-${resolvedBy}`)
  const t0 = stateful.mountAndRender(
    stateful.ReactShim.createElement(StructuredPermissionCard, {
      sessionId: 'sess-sample',
      pane: '%0',
      agentSession: 'sid-alpha',
      request: req,
      onDone: (by) => doneCalls.push(by),
    }),
  )
  const btn = findPrimaryApproveButton(t0, 'claude')
  assert.ok(btn, `Item 8 (${resolvedBy}): expected Allow button`)
  btn.props.onClick()
  await new Promise((r) => setImmediate(r))

  const treeAfter = stateful.getTree()
  const alerts = collectNodes(treeAfter, (n) => n.props?.role === 'alert')
  assert.equal(
    alerts.length,
    0,
    `Item 8 (${resolvedBy}): already_resolved must NOT render plain role="alert" error line`,
  )
  const warnRows = collectNodes(
    treeAfter,
    (n) =>
      typeof n.props?.className === 'string' &&
      n.props.className.split(/\s+/).includes('convo-ask-receipt') &&
      n.props.className.split(/\s+/).includes('is-warn'),
  )
  assert.equal(
    warnRows.length,
    1,
    `Item 8 (${resolvedBy}): already_resolved must render card-inline .convo-ask-receipt.is-warn status row`,
  )
  assert.ok(
    collectNodes(warnRows[0], (n) => n.type === 'svg').length > 0,
    `Item 8 (${resolvedBy}): warning status row must include an SVG icon`,
  )
  assert.equal(doneCalls.length, 1, `Item 8 (${resolvedBy}): onDone must fire once`)
}

stateful.reset()
console.log('test-round5-receipts.mjs: all assertions passed')
