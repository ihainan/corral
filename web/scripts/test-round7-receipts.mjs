import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const srcDir = join(here, '..', 'src')

// Controllable fake clock + timer queue.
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
  fakeTimers.set(id, { id, fn, at: fakeNowMs + Math.max(0, Number(delay) || 0), delay: Math.max(0, Number(delay) || 0), interval: 0 })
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
  fakeTimers.set(id, { id, fn, at: fakeNowMs + ms, delay: ms, interval: ms })
  return id
}
function fakeClearInterval(id) {
  if (clockMode !== 'fake') return clearInterval(id)
  fakeTimers.delete(id)
}
function activeTimerCount() {
  return fakeTimers.size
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
globalThis.__ROUND7_REACT__ = stateful.ReactShim

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(`
const R = globalThis.__ROUND7_REACT__;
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
const R = globalThis.__ROUND7_REACT__;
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

globalThis.__ROUND7_API_HANDLER__ = async () => {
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
  return globalThis.__ROUND7_API_HANDLER__(method, path, body);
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
const R = globalThis.__ROUND7_REACT__;
export function OwnBox() { return R.createElement('div', { className: 'own-box-stub' }); }
`)
const showTerminalUrl = makeStubUrl(`export const ShowTerminal = {};`)
const structuredPlanCardUrl = makeStubUrl(`
const R = globalThis.__ROUND7_REACT__;
export function StructuredPlanCard() { return R.createElement('div', { className: 'plan-card-stub' }); }
`)
const sendTextUrl = transpileFile(join(srcDir, 'terminal', 'sendText.ts'))
const convoCarryUrl = transpileFile(join(srcDir, 'terminal', 'convoCarry.ts'))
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

const convoCarry = await import(convoCarryUrl)
const structuredPermLogic = await import(structuredPermLogicUrl)
const { StructuredPermissionStack, ApprovalStatusRow, outcomeTextFor, useActivePermissionOutcome } = await import(structuredPermCardUrl)

function makeTimedCodexQuestion(id, now, remainingMs = 1000) {
  return {
    id,
    agent_kind: 'codex',
    tool_name: 'codex.question',
    tool_input: {
      questions: [
        {
          id: 'q1',
          header: 'Env',
          question: 'Pick target environment?',
          options: [{ label: 'Staging', description: 'Deploy to staging' }],
        },
      ],
    },
    created_at_ms: now,
    expires_at_ms: now + remainingMs,
    remaining_ms: remainingMs,
  }
}

function makeTimedOpenCodePermission(id, now, remainingMs = 1000) {
  return {
    id,
    agent_kind: 'opencode',
    kind: 'permission',
    tool_name: 'shell',
    tool_input: {
      permission: 'bash',
      patterns: ['echo ok'],
      metadata: { command: 'echo ok' },
    },
    created_at_ms: now,
    expires_at_ms: now + remainingMs,
    remaining_ms: remainingMs,
  }
}

function makeTimedClaudeSubagent(id, now, remainingMs = 1000) {
  return {
    id,
    agent_kind: 'claude',
    agent_id: 'subagent-7',
    tool_name: 'Bash',
    tool_input: { command: 'pwd' },
    created_at_ms: now,
    expires_at_ms: now + remainingMs,
    remaining_ms: remainingMs,
  }
}

function makeReceipt(id, agentSession, verdict = 'answered') {
  return {
    id: 701,
    session_id: 'sess-sample',
    pane: '%0',
    agent_session: agentSession,
    instance_id: id,
    tool_name: 'codex.question',
    verdict,
    choice_label: verdict === 'answered' ? 'Answered' : 'Allowed',
    actor_source: 'rpc',
    username: 'alice',
    created_at: Date.now(),
  }
}

// ============================================================================
// Item 1 (P2): Timed codex.question (remaining_ms=1000) receives matching
// `answered` push receipt at 700ms BEFORE deadline (1000ms), then HTTP returns
// 200 resolved_by=corral + same receipt at 1050ms.
//   - Deadline at 1000ms MUST NOT fire `timeout`!
//   - HTTP success at 1050ms MUST invoke `onReceiptConfirmed` and `onDone('corral')`
//     once each using the LATEST v2 closure!
//   - Also verify external receipt stops deadline timers for OpenCode & Claude
//     even when `busy === false` (answered in another tab).
// ============================================================================
await withFakeClock(1_700_000_000_000, async () => {
  stateful.reset()
  let resolveRPC
  globalThis.__ROUND7_API_HANDLER__ = () =>
    new Promise((resolve) => {
      resolveRPC = resolve
    })

  const reqX = makeTimedCodexQuestion('req-cx-q1', Date.now(), 1000)
  const pushRec = makeReceipt('req-cx-q1', 'sid-alpha', 'answered')
  const doneCalls = []
  const receiptCalls = []
  const released = new Set()

  let closureVersion = 'v1'
  let currentReceipts = []
  const renderParent = () => {
    const visible = [reqX].filter((r) => !released.has(r.id))
    const ver = closureVersion
    return stateful.mountAndRender(
      visible.length > 0
        ? stateful.ReactShim.createElement(StructuredPermissionStack, {
            sessionId: 'sess-sample',
            pane: '%0',
            agentSession: 'sid-alpha',
            requests: visible,
            receipts: currentReceipts,
            onDone: (id, by) => {
              doneCalls.push({ id, by, closure: ver })
              released.add(id)
              renderParent()
            },
            onReceiptConfirmed: (rec) => {
              receiptCalls.push({ id: rec.instance_id, closure: ver })
            },
          })
        : null,
    )
  }

  // Step 0: mount timed codex.question (remaining_ms=1000) and click single answer option.
  const t0 = renderParent()
  const optBtn = collectNodes(
    t0,
    (n) => n.type === 'button' && typeof n.props?.className === 'string' && n.props.className.includes('convo-ask-opt'),
  )[0]
  assert.ok(optBtn, 'Item 1: expected single option button on codex.question')
  optBtn.props.onClick()
  assert.ok(typeof resolveRPC === 'function', 'Item 1: clicking single codex.question option must start RPC')

  // Step 1 (t=700ms): matching `answered` push receipt arrives, parent re-renders with NEW v2 closures.
  advanceFakeClock(700)
  closureVersion = 'v2'
  currentReceipts = [pushRec]
  renderParent()

  // Step 2 (t=1000ms): original deadline arrives -> MUST NOT fire timeout or unmount card!
  advanceFakeClock(300)
  assert.equal(
    doneCalls.length,
    0,
    `Item 1 (codex.question): deadline at 1000ms must NOT fire timeout after matching push receipt (got ${JSON.stringify(doneCalls)})`,
  )
  assert.equal(released.size, 0, 'Item 1 (codex.question): card must remain mounted until HTTP settles')

  // Step 3 (t=1050ms): HTTP returns 200, resolved_by=corral, same receipt.
  advanceFakeClock(50)
  resolveRPC({ ok: true, id: 'req-cx-q1', resolved_by: 'corral', receipt: pushRec })
  await new Promise((r) => setImmediate(r))

  assert.equal(doneCalls.length, 1, `Item 1: expected 1 onDone call, got ${JSON.stringify(doneCalls)}`)
  assert.deepEqual(doneCalls[0], { id: 'req-cx-q1', by: 'corral', closure: 'v2' }, 'Item 1: onDone must use latest v2 closure')
  assert.equal(receiptCalls.length, 1, `Item 1: expected 1 onReceiptConfirmed call, got ${JSON.stringify(receiptCalls)}`)
  assert.deepEqual(receiptCalls[0], { id: 'req-cx-q1', closure: 'v2' }, 'Item 1: onReceiptConfirmed must use latest v2 closure')
})

// Item 1B: External receipt stops deadline timer even when NOT submitting (busy === false)
// across Codex, OpenCode, AND Claude subagent!
for (const [label, makeReq, verdict] of [
  ['codex.question', (now) => makeTimedCodexQuestion('req-ext-cx', now, 1000), 'answered'],
  ['opencode.perm', (now) => makeTimedOpenCodePermission('req-ext-oc', now, 1000), 'allowed'],
  ['claude.subagent', (now) => makeTimedClaudeSubagent('req-ext-cl', now, 1000), 'allowed'],
]) {
  await withFakeClock(1_700_000_050_000, async () => {
    stateful.reset()
    const req = makeReq(Date.now())
    const rec = makeReceipt(req.id, 'sid-alpha', verdict)
    const doneCalls = []
    stateful.mountAndRender(
      stateful.ReactShim.createElement(StructuredPermissionStack, {
        sessionId: 'sess-sample',
        pane: '%0',
        agentSession: 'sid-alpha',
        requests: [req],
        receipts: [],
        onDone: (id, by) => doneCalls.push({ id, by }),
      }),
    )
    assert.ok(activeTimerCount() >= 1, `Item 1B (${label}): deadline timer must start before push receipt`)
    advanceFakeClock(700)
    // Matching external receipt arrives while busy === false (answered from another tab).
    stateful.mountAndRender(
      stateful.ReactShim.createElement(StructuredPermissionStack, {
        sessionId: 'sess-sample',
        pane: '%0',
        agentSession: 'sid-alpha',
        requests: [req],
        receipts: [rec],
        onDone: (id, by) => doneCalls.push({ id, by }),
      }),
    )
    assert.equal(activeTimerCount(), 0, `Item 1B (${label}): matching external receipt must cancel deadline timer immediately`)
    advanceFakeClock(1_000)
    assert.equal(
      doneCalls.length,
      0,
      `Item 1B (${label}): passing original deadline after external receipt must NOT fire timeout (got ${JSON.stringify(doneCalls)})`,
    )
  })
}

// ============================================================================
// Item 2 (P2): Once submission has started (`busy === true`), local countdown
// MUST NOT preempt the in-flight RPC with `timeout` while the gateway performs
// live pane verification (e.g. click at 700ms, deadline at 1000ms, HTTP 200
// `corral` returns at 1350ms). Tested across Claude subagent, Codex, OpenCode!
// ============================================================================
for (const [label, makeReq, findBtn, verdict] of [
  [
    'claude.subagent',
    (now) => makeTimedClaudeSubagent('req-busy-cl', now, 1000),
    (tree) => collectNodes(tree, (n) => n.type === 'button' && !n.props?.disabled).find((b) => /allow/i.test(textOf(b)) && !/deny/i.test(textOf(b))),
    'allowed',
  ],
  [
    'codex.question',
    (now) => makeTimedCodexQuestion('req-busy-cx', now, 1000),
    (tree) => collectNodes(tree, (n) => n.type === 'button' && typeof n.props?.className === 'string' && n.props.className.includes('convo-ask-opt'))[0],
    'answered',
  ],
  [
    'opencode.perm',
    (now) => makeTimedOpenCodePermission('req-busy-oc', now, 1000),
    (tree) => collectNodes(tree, (n) => n.type === 'button' && typeof n.props?.className === 'string' && n.props.className.includes('convo-ask-opt'))[0],
    'allowed',
  ],
]) {
  await withFakeClock(1_700_000_100_000, async () => {
    stateful.reset()
    let resolveRPC
    let rejectRPC
    globalThis.__ROUND7_API_HANDLER__ = () =>
      new Promise((resolve, reject) => {
        resolveRPC = resolve
        rejectRPC = reject
      })

    const req = makeReq(Date.now())
    const doneCalls = []
    const receiptCalls = []
    const released = new Set()

    const renderParent = () => {
      const visible = [req].filter((r) => !released.has(r.id))
      return stateful.mountAndRender(
        visible.length > 0
          ? stateful.ReactShim.createElement(StructuredPermissionStack, {
              sessionId: 'sess-sample',
              pane: '%0',
              agentSession: 'sid-alpha',
              requests: visible,
              receipts: [],
              onDone: (id, by) => {
                doneCalls.push({ id, by })
                released.add(id)
                renderParent()
              },
              onReceiptConfirmed: (rec) => receiptCalls.push(rec),
            })
          : null,
      )
    }

    const t0 = renderParent()
    // t=700ms: user clicks Allow/Answer; RPC begins (busy=true).
    advanceFakeClock(700)
    const btn = findBtn(t0)
    assert.ok(btn, `Item 2 (${label}): expected primary action button`)
    btn.props.onClick()
    assert.ok(typeof resolveRPC === 'function', `Item 2 (${label}): RPC must be in flight`)

    // t=1000ms & t=1300ms: past original 1000ms deadline while gateway live-checks pane (550ms)!
    advanceFakeClock(600)
    assert.equal(
      doneCalls.length,
      0,
      `Item 2 (${label}): local countdown must NOT fire timeout while submission is busy (got ${JSON.stringify(doneCalls)})`,
    )
    assert.equal(released.size, 0, `Item 2 (${label}): card must stay mounted while RPC is in flight`)

    // t=1350ms: HTTP returns 200 resolved_by=corral + matching receipt.
    advanceFakeClock(50)
    resolveRPC({ ok: true, id: req.id, resolved_by: 'corral', receipt: makeReceipt(req.id, 'sid-alpha', verdict) })
    await new Promise((r) => setImmediate(r))

    assert.equal(doneCalls.length, 1, `Item 2 (${label}): expected 1 onDone call after slow HTTP success`)
    assert.deepEqual(doneCalls[0], { id: req.id, by: 'corral' })
    assert.equal(receiptCalls.length, 1, `Item 2 (${label}): expected 1 onReceiptConfirmed call`)
    void rejectRPC
  })
}

// Item 2B: If an in-flight submit FAILS transiently after deadline has already passed,
// clearing `busy` resumes deadline expiry cleanly (no permanently stuck card).
await withFakeClock(1_700_000_150_000, async () => {
  stateful.reset()
  let rejectRPC
  globalThis.__ROUND7_API_HANDLER__ = () =>
    new Promise((_resolve, reject) => {
      rejectRPC = reject
    })
  const req = makeTimedClaudeSubagent('req-busy-fail', Date.now(), 1000)
  const doneCalls = []
  const t0 = stateful.mountAndRender(
    stateful.ReactShim.createElement(StructuredPermissionStack, {
      sessionId: 'sess-sample',
      pane: '%0',
      agentSession: 'sid-alpha',
      requests: [req],
      receipts: [],
      onDone: (id, by) => doneCalls.push({ id, by }),
    }),
  )
  advanceFakeClock(700)
  const btn = collectNodes(t0, (n) => n.type === 'button' && !n.props?.disabled).find((b) => /allow/i.test(textOf(b)) && !/deny/i.test(textOf(b)))
  btn.props.onClick()
  advanceFakeClock(500) // t=1200ms > 1000ms while busy -> still 0 timeout!
  assert.equal(doneCalls.length, 0, 'Item 2B: no timeout while busy')
  rejectRPC(new Error('network blip'))
  await new Promise((r) => setImmediate(r))
  assert.equal(doneCalls.length, 1, 'Item 2B: after transient error clears busy past deadline, timeout fires once')
  assert.deepEqual(doneCalls[0], { id: 'req-busy-fail', by: 'timeout' })
})

// ============================================================================
// Item 3 (P2): Real tmux pane completion (`pane: undefined -> '%0'` with
// `bind.pane === '%0'`) using REAL production `keyOf`, `shouldCarryConvo`,
// `remember`, `convoFromKept`, `useConversation`, and `useActivePermissionOutcome`
// MUST inherit dismissed permission_outcome state from `"A "` to `"A %0"`.
// ============================================================================
{
  const convoSrc = readFileSync(join(srcDir, 'terminal', 'conversation.ts'), 'utf8')
  const keyOfLine = convoSrc.split('\n').find((l) => l.startsWith('const keyOf ='))
  assert.ok(keyOfLine, 'Item 3: must locate production keyOf in conversation.ts')
  const rememberStart = convoSrc.indexOf('function remember(')
  const rememberEnd = convoSrc.indexOf('\n// ', convoSrc.indexOf('if (!prev || prev.sig !== built.sig || evicted) notifyKept()', rememberStart))
  const fromKeptStart = convoSrc.indexOf('function convoFromKept(')
  const hookStart = convoSrc.indexOf('export function useConversation(')
  const hookEnd = convoSrc.indexOf('\nexport ', hookStart + 1)
  assert.ok(
    rememberStart >= 0 && rememberEnd > rememberStart && fromKeptStart > rememberEnd && hookStart > fromKeptStart && hookEnd > hookStart,
    'Item 3: must locate production remember, convoFromKept, and useConversation in conversation.ts',
  )

  const transpileSnippet = (src) =>
    ts.transpileModule(src, {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
    }).outputText

  const keyOfJs = transpileSnippet(keyOfLine)
  const rememberJs = transpileSnippet(convoSrc.slice(rememberStart, rememberEnd))
  const fromKeptJs = transpileSnippet(convoSrc.slice(fromKeptStart, hookStart))
  const hookJs = transpileSnippet(convoSrc.slice(hookStart, hookEnd).replace(/^export /, ''))

  const keptMap = new Map()
  const pendingRenames = new Map()
  const keptScreens = new Map()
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
    kept: keptMap,
    pendingRenames,
    keptScreens,
    notifyKept: () => {},
    KEEP: 32,
    TAIL: 20,
    buildKeptSummary: () => ({ summary: {}, sig: 's1', rawTitle: '', paneTitle: '', supersededTitle: '', pendingRename: undefined }),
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
    carryDismissedPermissionOutcomes: structuredPermLogic.carryDismissedPermissionOutcomes,
    latestConvoEntryMs: structuredPermLogic.latestConvoEntryMs,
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
    shouldCarryConvo: convoCarry.shouldCarryConvo,
    authGen: () => 1,
    persistAgentTitle: () => {},
    resolveKeptLogTitle: () => '',
    resolveWorkingSince: () => undefined,
    classifyConvoExit: () => null,
    isInterruptedTurn: () => false,
  }

  const { keyOf, remember, convoFromKept, useConversation } = new Function(
    'env',
    `with (env) {\n${keyOfJs}\n${rememberJs}\n${fromKeptJs}\n${hookJs}\nreturn { keyOf, remember, convoFromKept, useConversation };\n}`,
  )(envBase)
  assert.equal(keyOf('sess-A', undefined), 'sess-A ', 'Item 3: must use real production keyOf format')
  assert.equal(keyOf('sess-A', '%0'), 'sess-A %0', 'Item 3: must use real production keyOf format')

  let lastConvo = null
  let lastHookOutcome = undefined
  function TmuxCarryHarness({ sid, pane }) {
    lastConvo = useConversation(sid, true, pane)
    const receiptPane = pane ?? ''
    lastHookOutcome = useActivePermissionOutcome(lastConvo.permissionOutcome, {
      latestEntryMs: structuredPermLogic.latestConvoEntryMs(lastConvo.entries),
      agentRunning: lastConvo.agentStatus === 'busy',
      resetKey: `${sid} ${receiptPane}`,
    })
    return null
  }

  await withFakeClock(clock, async () => {
    stateful.reset()
    keptMap.clear()
    pendingRenames.clear()
    keptScreens.clear()
    pendingReads = []
    structuredPermLogic.clearDismissedPermissionOutcomes()

    const outcomeT = clock - 1000
    const outcome = { id: 'req-carry-x', tool_name: 'Bash', reason: 'corral', at_ms: outcomeT }
    const makeRes = (agentStatus) => ({
      available: true,
      gen: 1,
      rev: 1,
      entries: [],
      bind: { agent: 'claude', pane: '%0', session: 'sid-a' },
      agent_status: agentStatus,
      permission_outcome: outcome,
    })

    // 1. Mount tmux session A with pane=undefined (real production key "sess-A ").
    stateful.mountAndRender(stateful.ReactShim.createElement(TmuxCarryHarness, { sid: 'sess-A', pane: undefined }))
    assert.equal(pendingReads.length, 1)
    pendingReads.shift().resolve(makeRes('idle'))
    await new Promise((r) => setImmediate(r))
    assert.equal(lastConvo.permissionOutcome?.id, 'req-carry-x', 'Item 3: step 1 idle shows outcome')
    assert.equal(lastHookOutcome?.id, 'req-carry-x', 'Item 3: step 1 hook shows outcome')

    // 2. Agent enters busy -> hides outcome.
    clock += 2000
    advanceFakeClock(2100)
    assert.equal(pendingReads.length, 1)
    pendingReads.shift().resolve(makeRes('busy'))
    await new Promise((r) => setImmediate(r))
    assert.equal(lastConvo.permissionOutcome, undefined, 'Item 3: step 2 busy hides outcome')
    assert.equal(lastHookOutcome, undefined, 'Item 3: step 2 hook hides outcome')

    // 3. Agent returns to idle within 25s -> stays hidden.
    clock += 2000
    advanceFakeClock(2100)
    assert.equal(pendingReads.length, 1)
    pendingReads.shift().resolve(makeRes('idle'))
    await new Promise((r) => setImmediate(r))
    assert.equal(lastConvo.permissionOutcome, undefined, 'Item 3: step 3 idle stays hidden')

    // 4. Sessions summary completes pane -> '%0' (matching bind.pane='%0').
    // Production pane effect carries kept["sess-A "] -> kept["sess-A %0"] AND MUST carry dismissed outcomes!
    pendingReads = []
    clock += 2000
    stateful.mountAndRender(stateful.ReactShim.createElement(TmuxCarryHarness, { sid: 'sess-A', pane: '%0' }))
    assert.equal(
      lastConvo.permissionOutcome,
      undefined,
      'Item 3: step 4 completing pane undefined -> %0 MUST keep outcome hidden on carried hydration',
    )
    assert.equal(
      lastHookOutcome,
      undefined,
      'Item 3: step 4 useActivePermissionOutcome on "sess-A %0" MUST keep outcome hidden',
    )

    // 5. Next idle poll on pane '%0' -> MUST STILL stay hidden!
    assert.equal(pendingReads.length, 1, 'Item 3: pane completion must trigger read on %0')
    pendingReads.shift().resolve(makeRes('idle'))
    await new Promise((r) => setImmediate(r))
    assert.equal(
      lastConvo.permissionOutcome,
      undefined,
      'Item 3: step 5 next idle poll on %0 MUST STILL keep outcome hidden',
    )
    assert.equal(lastHookOutcome, undefined, 'Item 3: step 5 hook on %0 MUST STILL stay hidden')

    // 6. Negative check: a DIFFERENT pane '%3' (bind.pane='%0' != '%3') must NOT inherit dismissed state!
    const otherOutcome = structuredPermLogic.resolveActivePermissionOutcome(
      undefined,
      outcome,
      { nowMs: clock, latestEntryMs: outcomeT - 1000, agentRunning: false },
      keyOf('sess-A', '%3'),
    )
    assert.equal(
      otherOutcome?.id,
      'req-carry-x',
      'Item 3: unrelated pane %3 must NOT inherit dismissed outcomes from pane %0',
    )

    // 7. Remount path: session A2 hidden while pane=undefined, switched away to B,
    //    then remounted directly with pane='%0' (bind.pane='%0'). Must stay hidden!
    stateful.reset()
    pendingReads = []
    const outcome2 = { id: 'req-carry-y', tool_name: 'Bash', reason: 'corral', at_ms: clock - 500 }
    const makeRes2 = (agentStatus) => ({
      available: true,
      gen: 1,
      rev: 1,
      entries: [],
      bind: { agent: 'claude', pane: '%0', session: 'sid-a2' },
      agent_status: agentStatus,
      permission_outcome: outcome2,
    })
    stateful.mountAndRender(stateful.ReactShim.createElement(TmuxCarryHarness, { sid: 'sess-A2', pane: undefined }))
    pendingReads.shift().resolve(makeRes2('idle'))
    await new Promise((r) => setImmediate(r))
    assert.equal(lastConvo.permissionOutcome?.id, 'req-carry-y', 'Item 3B: initial idle shows outcome')
    clock += 2000
    advanceFakeClock(2100)
    pendingReads.shift().resolve(makeRes2('busy'))
    await new Promise((r) => setImmediate(r))
    assert.equal(lastConvo.permissionOutcome, undefined, 'Item 3B: busy hides outcome')
    // Switch away (unmount A2) and remount A2 directly with pane='%0'.
    stateful.reset()
    pendingReads = []
    clock += 2000
    stateful.mountAndRender(stateful.ReactShim.createElement(TmuxCarryHarness, { sid: 'sess-A2', pane: '%0' }))
    assert.equal(pendingReads.length, 1)
    pendingReads.shift().resolve(makeRes2('idle'))
    await new Promise((r) => setImmediate(r))
    assert.equal(
      lastConvo.permissionOutcome,
      undefined,
      'Item 3B: remounting directly onto pane %0 after hiding on undefined pane must keep outcome hidden',
    )
    assert.equal(lastHookOutcome, undefined, 'Item 3B: hook must also keep outcome hidden')
  })
}

stateful.reset()
console.log('test-round7-receipts.mjs: all assertions passed')
