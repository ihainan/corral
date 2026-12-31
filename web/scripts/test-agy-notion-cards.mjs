// Comprehensive unit + headless Chrome multi-viewport geometry & screenshot test
// for Antigravity CLI Notion blockers (#1 WorkspaceTrustCard, #3 ProactiveFeedbackCard,
// P1 screen_digest closeDialog, subagent_detail/transcript_view split, and agySlash aliases).

import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createHash, randomBytes } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import { homedir, tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'
import {
  closeHttpServer,
  stopProcessGroup,
  testBrowserFlags,
  waitPageTarget,
  waitViewportReady,
} from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

globalThis.__TEST_REACT__ = React
let currentLang = 'zh-CN'
globalThis.localStorage = {
  getItem: (k) => (k === 'corral.lang' ? currentLang : null),
  setItem: () => {},
  removeItem: () => {},
}
Object.defineProperty(globalThis, 'navigator', {
  get: () => ({ language: currentLang }),
  configurable: true,
})
globalThis.document = { documentElement: { lang: currentLang }, hidden: false }
globalThis.window = { setTimeout, clearTimeout }

function loadTs(relPath, replacements = {}, isJsx = false) {
  let src = readSrc(relPath)
  for (const [from, to] of Object.entries(replacements)) {
    src = src.replaceAll(`'${from}'`, `'${to}'`).replaceAll(`"${from}"`, `"${to}"`)
  }
  const js = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isJsx ? { jsx: ts.JsxEmit.React, jsxFactory: 'React.createElement', jsxFragmentFactory: 'React.Fragment' } : {}),
    },
  }).outputText
  const body = isJsx ? `import React from '${replacements.react}';\n${js}` : js
  return `data:text/javascript;base64,${Buffer.from(body).toString('base64')}`
}

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const Fragment = React.Fragment
export const useEffect = (...a) => (globalThis.__TEST_HOOKS__?.useEffect ? globalThis.__TEST_HOOKS__.useEffect(...a) : React.useEffect(...a))
export const useRef = (...a) => (globalThis.__TEST_HOOKS__?.useRef ? globalThis.__TEST_HOOKS__.useRef(...a) : React.useRef(...a))
export const useState = (...a) => (globalThis.__TEST_HOOKS__?.useState ? globalThis.__TEST_HOOKS__.useState(...a) : React.useState(...a))
export default React
`,
).toString('base64')}`

const storageStubUrl = 'data:text/javascript,export const local = { get: () => null, set: () => {}, del: () => {} }'
const i18nUrl = loadTs('../src/i18n.ts', { './storage': storageStubUrl })

class TestApiError extends Error {
  constructor(status, code, message, extra = {}) {
    super(message || code)
    this.status = status
    this.code = code
    this.extra = extra
  }
}
globalThis.__TEST_API_ERROR__ = TestApiError
const apiStubUrl = `data:text/javascript;base64,${Buffer.from(
  `export const ApiError = globalThis.__TEST_API_ERROR__
export const errorText = (e) => (e instanceof Error ? e.message : String(e))
`,
).toString('base64')}`

const i18n = await import(i18nUrl)
const agySlash = await import(loadTs('../src/terminal/agySlash.ts'))
const livePolicy = await import(loadTs('../src/terminal/liveTerminalPolicy.ts'))
const sendView = await import(loadTs('../src/terminal/sendView.ts', { '../i18n': i18nUrl }))
const busyCode = await import(loadTs('../src/terminal/busyCode.ts'))
const agyCards = await import(
  loadTs(
    '../src/terminal/AgyNativeCards.tsx',
    { react: reactStubUrl, '../api': apiStubUrl, '../i18n': i18nUrl },
    true,
  ),
)

const HEX16 = '0123456789abcdef'
const HEX64 = 'a'.repeat(64)

// ============================================================================
// 1. agySlash.ts: 6 official aliases
// ============================================================================
{
  assert.deepEqual(agySlash.classifyAgySlashCommand('/switch'), { tier: 'A', action: 'open_runs', kind: 'model' })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/SWITCH'), { tier: 'A', action: 'open_runs', kind: 'model' })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/switch gemini-4-neon-high'), {
    tier: 'A',
    action: 'pick_model',
    model: 'gemini-4-neon-high',
  })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/conversations'), { tier: 'A', action: 'host_history' })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/CONVERSATIONS'), { tier: 'A', action: 'host_history' })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/auto'), { tier: 'A', action: 'pick_mode', mode: 'auto' })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/default'), { tier: 'A', action: 'pick_mode', mode: 'default' })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/accept-edits'), {
    tier: 'A',
    action: 'pick_mode',
    mode: 'acceptEdits',
  })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/ACCEPT-EDITS'), {
    tier: 'A',
    action: 'pick_mode',
    mode: 'acceptEdits',
  })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/undo'), { tier: 'A', action: 'rewind_hint' })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/UNDO'), { tier: 'A', action: 'rewind_hint' })
  // With extra arguments, bare-only aliases fall through rather than mis-routing.
  assert.deepEqual(agySlash.classifyAgySlashCommand('/auto extra'), { tier: 'C' })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/undo 2'), { tier: 'C' })
  assert.deepEqual(agySlash.classifyAgySlashCommand('/conversations extra'), { tier: 'C' })
}

// ============================================================================
// 2. liveTerminalPolicy.ts: supportsCloseDialog + screen_digest + 3-state split + survey/trust cards
// ============================================================================
{
  // supportsCloseDialog: claude always true; agy requires valid 16+ hex screen_digest and safe panel reason.
  assert.equal(livePolicy.supportsCloseDialog('claude'), true)
  assert.equal(livePolicy.supportsCloseDialog(undefined), true)
  assert.equal(livePolicy.supportsCloseDialog('agy'), false)
  assert.equal(livePolicy.supportsCloseDialog('agy', ''), false)
  assert.equal(livePolicy.supportsCloseDialog('agy', '12345'), false)
  assert.equal(livePolicy.supportsCloseDialog('agy', 'zzzzzzzzzzzzzzzz'), false)
  assert.equal(livePolicy.supportsCloseDialog('agy', HEX16), true)
  assert.equal(livePolicy.supportsCloseDialog('agy', HEX16, 'picker'), true)
  assert.equal(livePolicy.supportsCloseDialog('agy', HEX16, 'subagent_detail'), true)
  assert.equal(livePolicy.supportsCloseDialog('agy', HEX16, 'transcript_view'), true)
  assert.equal(livePolicy.supportsCloseDialog('agy', HEX16, 'workspace_trust'), false)
  assert.equal(livePolicy.supportsCloseDialog('agy', HEX16, 'proactive_feedback'), false)
  assert.equal(livePolicy.supportsCloseDialog('agy', HEX16, 'subagent_view'), false)
  assert.equal(livePolicy.supportsCloseDialog('codex', HEX16, 'picker'), false)

  // resolveBlockedBannerActions + closeMenuButtonLabelKey
  assert.equal(
    livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocker',
      agent: 'agy',
      activeBlocker: { bind: 'b', reason: 'picker', mode: 'terminal', screenDigest: HEX16, openedEndSeq: 0 },
    }).showCloseMenu,
    true,
  )
  assert.equal(
    livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocker',
      agent: 'agy',
      activeBlocker: { bind: 'b', reason: 'subagent_detail', mode: 'terminal', screenDigest: HEX16, openedEndSeq: 0 },
    }).showCloseMenu,
    true,
  )
  assert.equal(
    livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocker',
      agent: 'agy',
      activeBlocker: { bind: 'b', reason: 'transcript_view', mode: 'terminal', screenDigest: HEX16, openedEndSeq: 0 },
    }).showCloseMenu,
    true,
  )
  assert.equal(
    livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocker',
      agent: 'agy',
      activeBlocker: { bind: 'b', reason: 'subagent_view', mode: 'terminal', screenDigest: HEX16, openedEndSeq: 0 },
    }).showCloseMenu,
    false,
  )
  assert.equal(
    livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocker',
      agent: 'agy',
      activeBlocker: { bind: 'b', reason: 'proactive_feedback', mode: 'survey_card', screenDigest: HEX16, surveyDigest: HEX16, openedEndSeq: 0 },
    }).showCloseMenu,
    false,
  )
  assert.equal(
    livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocker',
      agent: 'agy',
      activeBlocker: { bind: 'b', reason: 'workspace_trust', mode: 'trust_card', screenDigest: HEX16, trustDigest: HEX16, workspacePath: '/tmp/p', openedEndSeq: 0 },
    }).showCloseMenu,
    false,
  )
  assert.equal(livePolicy.closeMenuButtonLabelKey('subagent_detail'), 'agents.closeSubagentDetail')
  assert.equal(livePolicy.closeMenuButtonLabelKey('transcript_view'), 'agents.closeTranscriptView')
  assert.equal(livePolicy.closeMenuButtonLabelKey('picker'), 'agents.closeMenu')

  // proactive_feedback NEVER auto-opens raw terminal; routes to survey_card when digest present, else hint.
  assert.equal(
    livePolicy.decideLiveTerminal({ code: 'proactive_feedback', agent: 'agy', hasBind: true, surveyDigest: HEX16 }),
    'survey_card',
  )
  assert.equal(
    livePolicy.shouldOpenLiveTerminal({ code: 'proactive_feedback', agent: 'agy', hasBind: true, surveyDigest: HEX16 }),
    false,
  )
  assert.equal(
    livePolicy.decideLiveTerminal({ code: 'proactive_feedback', agent: 'agy', hasBind: true }),
    'hint',
  )
  assert.equal(
    livePolicy.shouldOpenLiveTerminal({ code: 'proactive_feedback', agent: 'agy', hasBind: true }),
    false,
  )

  // workspace_trust on agy routes to trust_card when path + digest present, else falls back to open.
  assert.equal(
    livePolicy.decideLiveTerminal({
      code: 'workspace_trust',
      agent: 'agy',
      hasBind: true,
      workspacePath: '/home/user/repo',
      trustDigest: HEX16,
    }),
    'trust_card',
  )
  assert.equal(
    livePolicy.decideLiveTerminal({ code: 'workspace_trust', agent: 'agy', hasBind: true }),
    'open',
  )

  // normalizeScreenBlocker supports both nested { blocker: { code, ... } } and flat { blocker: "proactive_feedback", ... }.
  assert.deepEqual(
    livePolicy.normalizeScreenBlocker({
      blocker: 'proactive_feedback',
      survey_digest: HEX16,
      screen_digest: HEX64,
    }),
    { code: 'proactive_feedback', survey_digest: HEX16, screen_digest: HEX64 },
  )
  assert.deepEqual(
    livePolicy.normalizeScreenBlocker({
      blocker: { code: 'workspace_trust', workspace_path: '/tmp/w', trust_digest: HEX16, screen_digest: HEX16 },
    }),
    { code: 'workspace_trust', workspace_path: '/tmp/w', trust_digest: HEX16, screen_digest: HEX16 },
  )

  // reduceBlockerOnScreen clears survey_card & trust_card when blocker disappears.
  const surveyState = { bind: 'b', reason: 'proactive_feedback', mode: 'survey_card', surveyDigest: HEX16, openedEndSeq: 1 }
  assert.deepEqual(
    livePolicy.reduceBlockerOnScreen(surveyState, 'agy', { screenChecked: true, screenBlocker: { code: '' } }),
    { next: null, resolved: true },
  )
  const trustState = { bind: 'b', reason: 'workspace_trust', mode: 'trust_card', workspacePath: '/tmp/w', trustDigest: HEX16, openedEndSeq: 1 }
  assert.deepEqual(
    livePolicy.reduceBlockerOnScreen(trustState, 'agy', { screenChecked: true, screenBlocker: { code: '' } }),
    { next: null, resolved: true },
  )
}

// ============================================================================
// 3. sendView.ts + busyCode.ts: human-readable refusals & no terminal kick for proactive_feedback
// ============================================================================
{
  i18n.setLang('zh-CN')
  assert.match(sendView.viewRefusal('proactive_feedback') ?? '', /选择评价或跳过/)
  assert.match(sendView.viewRefusal('subagent_detail') ?? '', /返回主对话（Esc）/)
  assert.match(sendView.viewRefusal('transcript_view') ?? '', /退出记录浏览（Esc）/)
  assert.equal(sendView.needsTerminalActionOnSendError('proactive_feedback'), false)
  assert.equal(sendView.needsTerminalActionOnSendError('subagent_detail'), true)
  assert.equal(sendView.needsTerminalActionOnSendError('transcript_view'), true)
  assert.equal(busyCode.isNothingPressedCode('proactive_feedback'), true)
  assert.equal(busyCode.isNothingPressedCode('subagent_detail'), true)
  assert.equal(busyCode.isNothingPressedCode('transcript_view'), true)

  i18n.setLang('en')
  assert.match(sendView.viewRefusal('proactive_feedback') ?? '', /Choose a rating or skip/)
  assert.match(sendView.viewRefusal('subagent_detail') ?? '', /Return to main chat \(Esc\)/)
  assert.match(sendView.viewRefusal('transcript_view') ?? '', /Exit transcript view \(Esc\)/)
}

// ============================================================================
// 4. Interactive behavior of AgyWorkspaceTrustCard & AgyProactiveFeedbackCard
// ============================================================================
function makeHookRunner() {
  const states = []
  const refs = []
  const effects = []
  const pendingEffects = []
  let sIdx = 0
  let rIdx = 0
  let eIdx = 0
  const hooks = {
    useState(init) {
      const i = sIdx++
      if (!(i in states)) states[i] = typeof init === 'function' ? init() : init
      const set = (v) => {
        states[i] = typeof v === 'function' ? v(states[i]) : v
      }
      return [states[i], set]
    },
    useRef(init) {
      const i = rIdx++
      if (!(i in refs)) refs[i] = { current: init }
      return refs[i]
    },
    useEffect(fn, deps) {
      const i = eIdx++
      const prev = effects[i]
      const changed =
        !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, k) => !Object.is(d, prev.deps[k]))
      if (changed) pendingEffects.push({ i, fn, deps })
    },
  }
  return {
    render(fn) {
      sIdx = 0
      rIdx = 0
      eIdx = 0
      pendingEffects.length = 0
      globalThis.__TEST_HOOKS__ = hooks
      let tree
      try {
        tree = fn()
      } finally {
        globalThis.__TEST_HOOKS__ = null
      }
      for (const eff of pendingEffects.splice(0)) {
        effects[eff.i]?.cleanup?.()
        const cleanup = eff.fn()
        effects[eff.i] = { deps: eff.deps, cleanup: typeof cleanup === 'function' ? cleanup : undefined }
      }
      return tree
    },
  }
}

function findEls(node, pred, out = []) {
  if (!node || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const c of node) findEls(c, pred, out)
    return out
  }
  if (pred(node)) out.push(node)
  if (node.props?.children) findEls(node.props.children, pred, out)
  return out
}

// 4a. AgyWorkspaceTrustCard: trust/exit submit, double-click lock, 409 screen_changed error + refresh
{
  i18n.setLang('zh-CN')
  const runner = makeHookRunner()
  const calls = []
  let refreshCount = 0
  let resolveSubmit
  const props = {
    workspacePath: '/home/user/projects/demo',
    trustDigest: HEX16,
    onSubmit: (action) => {
      calls.push(action)
      return new Promise((r, rej) => {
        resolveSubmit = { r, rej }
      })
    },
    onOpenTerminal: () => {},
    onRefresh: () => {
      refreshCount++
    },
  }
  const tree0 = runner.render(() => agyCards.AgyWorkspaceTrustCard(props))
  const trustBtn0 = findEls(tree0, (el) => el.type === 'button' && el.props?.['data-trust-action'] === 'trust')[0]
  const exitBtn0 = findEls(tree0, (el) => el.type === 'button' && el.props?.['data-trust-action'] === 'exit')[0]
  assert.ok(trustBtn0 && exitBtn0, 'expected both trust and exit buttons')

  // Fire trust; second click while in flight must be ignored.
  const p1 = trustBtn0.props.onClick()
  trustBtn0.props.onClick()
  assert.deepEqual(calls, ['trust'], 'double-click during submit must be ignored')

  // Mid-flight render shows disabled state & busy aria attribute.
  const treeBusy = runner.render(() => agyCards.AgyWorkspaceTrustCard(props))
  assert.equal(treeBusy.props['aria-busy'], true)
  const trustBtnBusy = findEls(treeBusy, (el) => el.type === 'button' && el.props?.['data-trust-action'] === 'trust')[0]
  assert.equal(trustBtnBusy.props.disabled, true)

  // Reject with 409 screen_changed -> shows alert & calls onRefresh.
  resolveSubmit.rej(new TestApiError(409, 'screen_changed', 'screen changed'))
  await p1
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(refreshCount, 1, '409 screen_changed must trigger automatic onRefresh')
  const treeErr = runner.render(() => agyCards.AgyWorkspaceTrustCard(props))
  const alertEl = findEls(treeErr, (el) => el.props?.role === 'alert')[0]
  assert.ok(alertEl, '409 screen_changed must render role=alert message')

  // Clicking exit submits action: 'exit'.
  const exitBtn1 = findEls(treeErr, (el) => el.type === 'button' && el.props?.['data-trust-action'] === 'exit')[0]
  const p2 = exitBtn1.props.onClick()
  resolveSubmit.r()
  await p2
  assert.deepEqual(calls, ['trust', 'exit'])
}

// 4b. AgyProactiveFeedbackCard (Option B): 4 native choices [1] Good / [2] Fine / [3] Bad / [0] Skip,
//     NO Open terminal button in idle state (only shown as recovery fallback on error), double-click lock, 409 refresh
{
  i18n.setLang('zh-CN')
  const htmlZh = renderToStaticMarkup(
    React.createElement(agyCards.AgyProactiveFeedbackCard, {
      surveyDigest: HEX16,
      onSubmitChoice: async () => {},
      onOpenTerminal: () => {},
      aboveComposer: true,
    }),
  )
  assert.match(htmlZh, /Antigravity CLI 使用体验如何？/)
  assert.match(htmlZh, /data-survey-action="good"[^>]*data-survey-choice="1"/)
  assert.match(htmlZh, /data-survey-action="fine"[^>]*data-survey-choice="2"/)
  assert.match(htmlZh, /data-survey-action="bad"[^>]*data-survey-choice="3"/)
  assert.match(htmlZh, /data-survey-action="skip"[^>]*data-survey-choice="0"/)
  assert.match(htmlZh, /好/)
  assert.match(htmlZh, /一般/)
  assert.match(htmlZh, /差/)
  assert.match(htmlZh, /跳过/)
  assert.doesNotMatch(htmlZh, /data-survey-action="terminal"/, 'idle survey card must NOT show Open terminal button')

  i18n.setLang('en')
  const htmlEn = renderToStaticMarkup(
    React.createElement(agyCards.AgyProactiveFeedbackCard, {
      surveyDigest: HEX16,
      onSubmitChoice: async () => {},
      onOpenTerminal: () => {},
      aboveComposer: true,
    }),
  )
  assert.match(htmlEn, /How’s the Antigravity CLI experience so far\?/)
  assert.match(htmlEn, /Good/)
  assert.match(htmlEn, /Fine/)
  assert.match(htmlEn, /Bad/)
  assert.match(htmlEn, /Skip/)
  assert.doesNotMatch(htmlEn, /data-survey-action="terminal"/, 'idle EN survey card must NOT show Open terminal button')

  const runner = makeHookRunner()
  const submittedChoices = []
  let refreshCount = 0
  let resolveSubmit
  const props = {
    surveyDigest: HEX16,
    onSubmitChoice: (choice) => {
      submittedChoices.push(choice)
      return new Promise((r, rej) => {
        resolveSubmit = { r, rej }
      })
    },
    onOpenTerminal: () => {},
    onRefresh: () => {
      refreshCount++
    },
  }
  const tree0 = runner.render(() => agyCards.AgyProactiveFeedbackCard(props))
  const btns = findEls(tree0, (el) => el.type === 'button')
  assert.equal(btns.length, 4, 'idle survey card must render exactly 4 choice buttons (good/fine/bad/skip)')
  assert.deepEqual(
    btns.map((b) => [b.props['data-survey-action'], b.props['data-survey-choice']]),
    [
      ['good', '1'],
      ['fine', '2'],
      ['bad', '3'],
      ['skip', '0'],
    ],
    'survey card must render choices in canonical [1] Good / [2] Fine / [3] Bad / [0] Skip order',
  )
  assert.equal(
    btns.some((b) => b.props['data-survey-action'] === 'terminal'),
    false,
    'idle survey card must not render terminal button before an error occurs',
  )

  // Click '1' (good), verify double-click lock blocks concurrent clicks, then reject with 409 screen_changed
  const goodBtn = btns.find((b) => b.props['data-survey-action'] === 'good')
  const skipBtn = btns.find((b) => b.props['data-survey-action'] === 'skip')
  assert.ok(goodBtn && skipBtn)
  const p = goodBtn.props.onClick()
  skipBtn.props.onClick()
  assert.deepEqual(submittedChoices, ['1'], 'double-click / concurrent choice during in-flight submit must be ignored')
  resolveSubmit.rej(new TestApiError(409, 'screen_changed', 'changed'))
  await p
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(refreshCount, 1, '409 screen_changed on survey submit must auto-refresh')

  // After error, terminal recovery button MUST appear alongside the 4 choices
  const treeErr = runner.render(() => agyCards.AgyProactiveFeedbackCard(props))
  const errAlert = findEls(treeErr, (el) => el.props?.role === 'alert')[0]
  assert.ok(errAlert, '409 screen_changed on survey submit must render role="alert" error')
  const errBtns = findEls(treeErr, (el) => el.type === 'button')
  assert.equal(errBtns.length, 5, 'survey card with error must reveal Open terminal recovery button')
  assert.ok(
    errBtns.some((b) => b.props['data-survey-action'] === 'terminal'),
    'error state must expose data-survey-action="terminal"',
  )

  // Updating surveyDigest via background refresh MUST NOT wipe the visible error or hide the terminal recovery button
  const refreshedProps = { ...props, surveyDigest: 'fedcba9876543210' }
  runner.render(() => agyCards.AgyProactiveFeedbackCard(refreshedProps))
  const treeAfterRefresh = runner.render(() => agyCards.AgyProactiveFeedbackCard(refreshedProps))
  const alertAfterRefresh = findEls(treeAfterRefresh, (el) => el.props?.role === 'alert')[0]
  assert.ok(alertAfterRefresh, 'updating surveyDigest after 409 failure must preserve visible role="alert" error')
  const btnsAfterRefresh = findEls(treeAfterRefresh, (el) => el.type === 'button')
  assert.equal(btnsAfterRefresh.length, 5, 'updating surveyDigest after 409 failure must keep Open terminal recovery button visible')
  assert.ok(
    btnsAfterRefresh.some((b) => b.props['data-survey-action'] === 'terminal'),
    'updating surveyDigest after 409 failure must preserve data-survey-action="terminal"',
  )

  // Submitting '2', '3', '0' forwards exact choices cleanly
  for (const [action, expectedChoice] of [
    ['fine', '2'],
    ['bad', '3'],
    ['skip', '0'],
  ]) {
    const tNow = runner.render(() => agyCards.AgyProactiveFeedbackCard(props))
    const targetBtn = findEls(tNow, (el) => el.type === 'button').find((b) => b.props['data-survey-action'] === action)
    assert.ok(targetBtn, `missing button for ${action}`)
    const req = targetBtn.props.onClick()
    resolveSubmit.r()
    await req
    assert.equal(submittedChoices[submittedChoices.length - 1], expectedChoice)
  }
}

// 4c. Source contract wiring checks in ReplyDialog.tsx, PanelWindow.tsx, and AgentsChat.tsx
{
  const replySrc = readSrc('../src/terminal/ReplyDialog.tsx')
  const panelSrc = readSrc('../src/terminal/PanelWindow.tsx')
  const chatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(replySrc, /\/agy-trust/, 'ReplyDialog must wire /conversation/agy-trust')
  assert.match(replySrc, /\/agy-dismiss-survey/, 'ReplyDialog must wire /conversation/agy-dismiss-survey')
  assert.match(replySrc, /onSubmitChoice=\{async \(choice\) => \{[\s\S]*?survey_digest:\s*screen\.survey_digest!,\s*\.\.\.\(choice && choice !== '0' \? \{ choice \} : \{\}\),/, 'ReplyDialog must forward non-skip choice and omit choice on skip (0) for backward compatibility')
  assert.match(replySrc, /screen\.prompt_kind === 'agy_workspace_trust'/, 'ReplyDialog must check prompt_kind === agy_workspace_trust')
  assert.match(replySrc, /screen\.proactive_feedback === true/, 'ReplyDialog must check proactive_feedback === true')
  assert.match(replySrc, /readonlyReason === 'subagent_detail' \|\| readonlyReason === 'transcript_view'/, 'ReplyDialog modal must split subagent_detail and transcript_view')
  assert.match(replySrc, /inlineReadonlyReason === 'subagent_detail' \|\| inlineReadonlyReason === 'transcript_view'/, 'InlineReply must split subagent_detail and transcript_view')
  assert.match(chatSrc, /\/conversation\/agy-trust/, 'AgentsChat must wire /conversation/agy-trust')
  assert.match(chatSrc, /\/conversation\/agy-dismiss-survey/, 'AgentsChat must wire /conversation/agy-dismiss-survey')
  assert.match(chatSrc, /survey_digest:\s*curBlocker\.surveyDigest,\s*\.\.\.\(choice && choice !== '0' \? \{ choice \} : \{\}\)/, 'AgentsChat dismissAgySurvey must forward non-skip choice and omit choice on skip (0) for backward compatibility')
  assert.match(chatSrc, /onSubmitChoice=\{onDismissAgySurvey\}/, 'AgentsChat must pass onSubmitChoice to AgyProactiveFeedbackCard')
  assert.match(chatSrc, /screen_digest:\s*screenDigest/, 'AgentsChat closeDialog must forward screen_digest')
  assert.match(chatSrc, /closeMenuButtonLabelKey\(activeBlocker\?\.reason\)/, 'AgentsChat must use semantic Esc button label for subagent_detail / transcript_view')
  // P0-3: belt-and-suspenders PTY guard for inline agy panels vs full Terminal Mode
  assert.match(
    panelSrc,
    /const canPty = allowPty && !!paneId && \(!!live\?\.main \|\| agent !== 'agy'\)/,
    'PanelWindow must block raw PTY for inline agy panels while keeping live.main PTY enabled',
  )
  assert.match(
    chatSrc,
    /allowPty:\s*herdr && b\.agent !== 'agy'/,
    'AgentsChat replyTo.live must disable PTY for agy',
  )
  const allowPtyGuards = chatSrc.match(/allowPty=\{herdr && convoBindAgent !== 'agy'\}/g) ?? []
  assert.equal(allowPtyGuards.length, 2, 'AgentsChat panelOpen & showInlineLive PanelWindows must guard allowPty for agy')
}

// 4d. P0-3 behavioral verification: PanelWindow disables PTY for inline agy, enables for live.main & claude
{
  const panelSrc = readSrc('../src/terminal/PanelWindow.tsx')
  const stubbedPanelSrc = panelSrc
    .replace(
      /^import \{[^}]+\} from 'react'\r?\n/m,
      'const React = { createElement: (...a) => globalThis.__agyPwReact.createElement(...a), Fragment: globalThis.__agyPwReact.Fragment };\n' +
        'const Fragment = React.Fragment;\n' +
        'const useCallback = (...a) => globalThis.__agyPwReact.useCallback(...a);\n' +
        'const useEffect = (...a) => globalThis.__agyPwReact.useEffect(...a);\n' +
        'const useId = (...a) => globalThis.__agyPwReact.useId(...a);\n' +
        'const useLayoutEffect = (...a) => globalThis.__agyPwReact.useLayoutEffect(...a);\n' +
        'const useMemo = (...a) => globalThis.__agyPwReact.useMemo(...a);\n' +
        'const useRef = (...a) => globalThis.__agyPwReact.useRef(...a);\n' +
        'const useState = (...a) => globalThis.__agyPwReact.useState(...a);\n',
    )
    .replace(/^import \{ useWhenGone \} from '\.\.\/shown'\r?\n/m, 'const useWhenGone = () => ({ back() {}, gone() {} });\n')
    .replace(/^import \{ shouldIgnorePanelPollError \} from '\.\/busyCode'\r?\n/m, 'const shouldIgnorePanelPollError = () => false;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/api'\r?\n/m, 'const ApiError = globalThis.__TEST_API_ERROR__;\nconst errorText = (e) => String(e);\nconst api = (...args) => globalThis.__agyPwApi(...args);\n')
    .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const t = (k) => k;\n')
    .replace(/^import \{ isCoarse \} from '\.\.\/components\/ui'\r?\n/m, 'const isCoarse = () => false;\n')
    .replace(/^import \{ AppLink \} from '\.\.\/components\/AppLink'\r?\n/m, 'const AppLink = (p) => React.createElement("a", p);\n')
    .replace(/^import \{[^}]+\} from '\.\/ansi'\r?\n/m, 'const ansiLines = (txt) => (txt || "").split("\\n").map((line) => [{ text: line }]);\nconst trimAnsiLines = (ls) => ls;\nconst uniformAnsiBg = () => undefined;\n')
    .replace(/^import \{[^}]+\} from '\.\/agyQuotaDialog'\r?\n/m, 'const readAgyQuotaLimitDialog = () => null;\n')
    .replace(/^import \{[^}]+\} from '\.\/noticeDialog'\r?\n/m, 'const readNoticeDialog = () => null;\n')
    .replace(/^import type \{[^}]+\} from '\.\/PaneTerminal'\r?\n/m, '')
    .replace(/^import \{[^}]+\} from '\.\/panelSteady'\r?\n/m, 'const rememberPanelScreen = () => {};\nconst sendPanelKeySteadily = async ({ send, digest }) => send({ digest });\n')
    .replace(/^import \{[^}]+\} from '\.\/panelTouchKeys'\r?\n/m, 'const TOUCH_KEYS = [{ id: "enter", label: "Enter" }];\nconst PanelTouchKeys = (p) => React.createElement("PanelTouchKeysStub", p);\n')
    .replace(/^import \{ claimPaneTerminal \} from '\.\/termViewKeep'\r?\n/m, 'const claimPaneTerminal = () => {};\n')
    .replace(/^import type \{ ScreenBlocker \} from '\.\/liveTerminalPolicy'\r?\n/m, '')

  const js = ts.transpileModule(stubbedPanelSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
  }).outputText
  const origDocAdd = globalThis.document.addEventListener
  const origDocRem = globalThis.document.removeEventListener
  globalThis.document.addEventListener = () => {}
  globalThis.document.removeEventListener = () => {}
  globalThis.__agyPwReact = { createElement: React.createElement, Fragment: React.Fragment }
  const panelMod = await import(`data:text/javascript;base64,${Buffer.from(js).toString('base64')}`)

  function makePwHarness() {
    let cursor = 0
    const states = []
    const refs = []
    const callbacks = []
    const effects = []
    const pendingEffects = []
    const hooks = {
      createElement: React.createElement,
      Fragment: React.Fragment,
      useState(init) {
        const idx = cursor++
        if (!(idx in states)) states[idx] = typeof init === 'function' ? init() : init
        return [states[idx], (n) => { states[idx] = typeof n === 'function' ? n(states[idx]) : n }]
      },
      useRef(init) {
        const idx = cursor++
        if (!(idx in refs)) refs[idx] = { current: init }
        return refs[idx]
      },
      useCallback(fn, deps) {
        const idx = cursor++
        const prev = callbacks[idx]
        if (prev && deps && prev.deps && deps.length === prev.deps.length && deps.every((d, i) => Object.is(d, prev.deps[i]))) {
          return prev.fn
        }
        callbacks[idx] = { fn, deps }
        return fn
      },
      useMemo: (fn) => fn(),
      useId: () => 'agy-pw-id',
      useLayoutEffect: () => {},
      useEffect(fn, deps) {
        const idx = cursor++
        const prev = effects[idx]
        const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, i) => !Object.is(d, prev.deps[i]))
        if (changed) pendingEffects.push({ idx, fn, deps })
      },
    }
    return {
      hooks,
      render(props) {
        cursor = 0
        pendingEffects.length = 0
        const tree = panelMod.PanelWindow(props)
        for (const eff of pendingEffects.splice(0)) {
          effects[eff.idx]?.cleanup?.()
          const cleanup = eff.fn()
          effects[eff.idx] = { deps: eff.deps, cleanup: typeof cleanup === 'function' ? cleanup : undefined }
        }
        return tree
      },
      cleanup() {
        for (const e of effects) e?.cleanup?.()
      },
    }
  }

  const StubPaneTerminal = (p) => React.createElement('StubPaneTerminal', p)
  globalThis.__agyPwApi = async () => ({ text: 'ANSI screen', digest: 'd1', look: 'd1' })
  panelMod.__setPaneTerminalLoaderForTest(async () => ({ PaneTerminal: StubPaneTerminal }), true)
  await panelMod.preloadPaneTerminal()

  // Inline agy (!live.main) MUST NOT mount PaneTerminal even when allowPty=true.
  const hInlineAgy = makePwHarness()
  globalThis.__agyPwReact = hInlineAgy.hooks
  const inlineAgyTree = hInlineAgy.render({
    sid: 's-1',
    agent: 'agy',
    active: true,
    allowPty: true,
    press: () => ({ pane: 'p1' }),
    onSettled: () => {},
    toast: () => {},
    live: { canNotice: false },
  })
  assert.equal(findEls(inlineAgyTree, (el) => el.type === StubPaneTerminal).length, 0, 'P0-3: inline agy PanelWindow must never mount PaneTerminal PTY')
  assert.ok(findEls(inlineAgyTree, (el) => el.props?.className?.includes('convo-panelwin')).length > 0, 'P0-3: inline agy PanelWindow stays on ANSI view')
  hInlineAgy.cleanup()

  // Standalone full Terminal Mode (live.main === true) for agy MUST keep PTY enabled.
  const hMainAgy = makePwHarness()
  globalThis.__agyPwReact = hMainAgy.hooks
  const mainAgyTree = hMainAgy.render({
    sid: 's-1',
    agent: 'agy',
    active: true,
    allowPty: true,
    press: () => ({ pane: 'p1' }),
    onSettled: () => {},
    toast: () => {},
    live: { main: true },
  })
  assert.equal(findEls(mainAgyTree, (el) => el.type === StubPaneTerminal).length, 1, 'P0-3: standalone Terminal Mode (live.main) must keep PTY enabled for agy')
  hMainAgy.cleanup()

  // Inline claude PanelWindow MUST keep PTY enabled.
  const hInlineClaude = makePwHarness()
  globalThis.__agyPwReact = hInlineClaude.hooks
  const inlineClaudeTree = hInlineClaude.render({
    sid: 's-1',
    agent: 'claude',
    active: true,
    allowPty: true,
    press: () => ({ pane: 'p1' }),
    onSettled: () => {},
    toast: () => {},
    live: { canNotice: false },
  })
  assert.equal(findEls(inlineClaudeTree, (el) => el.type === StubPaneTerminal).length, 1, 'P0-3: inline claude PanelWindow must keep PTY enabled')
  hInlineClaude.cleanup()
}

// 4e. P1-8 behavioral verification: herdrTarget/convoTarget pid/start binding + AgySpecialReadonlyCard close-dialog gating
{
  const replySrc = readSrc('../src/terminal/ReplyDialog.tsx')
  const sf = ts.createSourceFile('ReplyDialog.tsx', replySrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
  function extractReplyDecl(name) {
    for (const st of sf.statements) {
      if ((ts.isFunctionDeclaration(st) || ts.isClassDeclaration(st)) && st.name?.text === name) {
        const raw = replySrc.slice(st.getStart(sf), st.getEnd()).replace(/^export\s+/, '')
        return ts.transpileModule(raw, {
          compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
        }).outputText
      }
    }
    throw new Error(`ReplyDialog decl not found: ${name}`)
  }

  // 4e-1: herdrTarget captures pid/start from GET .../screen and forwards to agy-trust, agy-dismiss-survey, close-dialog;
  //       convoTarget preserves bind.pid/bind.start even if undefined pid/start are passed.
  const apiCalls = []
  let mockScreenResp = { text: 'screen', digest: 'd1', pid: 4242, start: 987654321 }
  const targetMod = new Function(
    'env',
    `with (env) {\n${extractReplyDecl('herdrTarget')}\n${extractReplyDecl('convoTarget')}\nreturn { herdrTarget, convoTarget }\n}`,
  )({
    keepShown: (s) => s,
    noteKeptScreen: () => {},
    clearKeptScreen: () => {},
    steadily: async (fn, _sc, b) => fn(b),
    api: async (method, path, body) => {
      apiCalls.push({ method, path, body })
      if (method === 'GET' && path.endsWith('/screen')) return mockScreenResp
      return { ok: true }
    },
  })

  const ht = targetMod.herdrTarget('sess-1', { pane_id: 'w1:p2', agent: 'agy', session: 'conv-1' })
  await ht.screen()
  await ht.agyTrust({ workspace_path: '/home/user/projects/demo', trust_digest: HEX16, action: 'trust' })
  await ht.agyDismissSurvey({ survey_digest: HEX16, choice: '1', pid: undefined, start: undefined })
  await ht.agyCloseDialog({ screen_digest: HEX16 })

  assert.equal(apiCalls.length, 4)
  assert.equal(apiCalls[0].method, 'GET')
  assert.equal(apiCalls[0].path, '/api/sessions/sess-1/herdr/panes/w1%3Ap2/screen')
  assert.deepEqual(apiCalls[1], {
    method: 'POST',
    path: '/api/sessions/sess-1/conversation/agy-trust',
    body: {
      pane: 'w1:p2',
      session: 'conv-1',
      workspace_path: '/home/user/projects/demo',
      trust_digest: HEX16,
      action: 'trust',
      pid: 4242,
      start: 987654321,
    },
  })
  assert.deepEqual(apiCalls[2], {
    method: 'POST',
    path: '/api/sessions/sess-1/conversation/agy-dismiss-survey',
    body: {
      pane: 'w1:p2',
      session: 'conv-1',
      survey_digest: HEX16,
      choice: '1',
      pid: 4242,
      start: 987654321,
    },
  })
  assert.deepEqual(apiCalls[3], {
    method: 'POST',
    path: '/api/sessions/sess-1/conversation/close-dialog',
    body: {
      pane: 'w1:p2',
      session: 'conv-1',
      screen_digest: HEX16,
      pid: 4242,
      start: 987654321,
    },
  })

  // Explicit positive pid/start overrides cached values; missing pid/start on a newer screen clears stale values.
  apiCalls.length = 0
  mockScreenResp = { text: 'exited', digest: 'd2' }
  await ht.screen()
  await ht.agyCloseDialog({ screen_digest: HEX16 })
  assert.equal(apiCalls[1].body.pid, undefined, 'stale pid must be cleared when fresh screen omits pid')
  assert.equal(apiCalls[1].body.start, undefined, 'stale start must be cleared when fresh screen omits start')

  // P1-8 edge case: HerdrAgent with omitted/empty session MUST still include a valid session field
  // (falling back to /screen's session when present, else NO_SESSION zero UUID) in close-dialog / agy-trust / agy-dismiss-survey.
  apiCalls.length = 0
  mockScreenResp = { text: 'detail', digest: 'd-nosess', pid: 4242, start: 987654, screen_digest: HEX16 }
  const htNoSess = targetMod.herdrTarget('s1', { pane_id: 'w1:p1', agent: 'agy' })
  await htNoSess.screen()
  await htNoSess.agyCloseDialog({ screen_digest: HEX16 })
  await htNoSess.agyTrust({ workspace_path: '/home/user/projects/demo', trust_digest: HEX16, action: 'trust' })
  await htNoSess.agyDismissSurvey({ survey_digest: HEX16 })
  assert.deepEqual(apiCalls[1], {
    method: 'POST',
    path: '/api/sessions/s1/conversation/close-dialog',
    body: {
      pane: 'w1:p1',
      session: '00000000-0000-0000-0000-000000000000',
      screen_digest: HEX16,
      pid: 4242,
      start: 987654,
    },
  })
  assert.equal(apiCalls[2].body.session, '00000000-0000-0000-0000-000000000000')
  assert.equal(apiCalls[3].body.session, '00000000-0000-0000-0000-000000000000')

  // When /screen provides session while HerdrAgent.session is absent, forward /screen's session.
  apiCalls.length = 0
  mockScreenResp = { text: 'detail', digest: 'd-withsess', pid: 4242, start: 987654, screen_digest: HEX16, session: 'screen-sess-9' }
  await htNoSess.screen()
  await htNoSess.agyCloseDialog({ screen_digest: HEX16 })
  assert.deepEqual(apiCalls[1], {
    method: 'POST',
    path: '/api/sessions/s1/conversation/close-dialog',
    body: {
      pane: 'w1:p1',
      session: 'screen-sess-9',
      screen_digest: HEX16,
      pid: 4242,
      start: 987654,
    },
  })

  // convoTarget must never overwrite bind.pid / bind.start with undefined.
  apiCalls.length = 0
  const ct = targetMod.convoTarget('sess-2', { pane: 'w2:p1', pid: 777, start: 888999, session: 'conv-2', agent: 'agy' })
  await ct.agyTrust({ workspace_path: '/home/user/projects/demo', trust_digest: HEX16, action: 'exit', pid: undefined, start: undefined })
  await ct.agyDismissSurvey({ survey_digest: HEX16, pid: undefined, start: undefined })
  await ct.agyCloseDialog({ screen_digest: HEX16, pid: undefined, start: undefined })
  assert.equal(ct.hasProc, true)
  for (const call of apiCalls) {
    assert.equal(call.body.pid, 777, `convoTarget ${call.path} must retain bind.pid`)
    assert.equal(call.body.start, 888999, `convoTarget ${call.path} must retain bind.start`)
  }

  // 4e-2: ReplyDialog + AgySpecialReadonlyCard renders close button for subagent_detail & transcript_view
  //       when screen_digest + pid/start are present, hides it when pid/start missing or for subagent_view.
  i18n.setLang('zh-CN')
  async function runSpecialCardDialog(screenPayload) {
    let cursor = 0
    const states = []
    const refs = []
    const effects = []
    const pendingEffects = []
    const hooks = {
      useState(init) {
        const i = cursor++
        if (!(i in states)) states[i] = typeof init === 'function' ? init() : init
        return [states[i], (n) => { states[i] = typeof n === 'function' ? n(states[i]) : n }]
      },
      useRef(init) {
        const i = cursor++
        if (!(i in refs)) refs[i] = { current: init }
        return refs[i]
      },
      useEffect(fn, deps) {
        const i = cursor++
        const prev = effects[i]
        const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, k) => !Object.is(d, prev.deps[k]))
        if (changed) pendingEffects.push({ i, fn, deps })
      },
      useLayoutEffect() {},
      useContext: () => undefined,
    }
    const calls = []
    const mod = new Function(
      'env',
      `with (env) {\n${extractReplyDecl('AgySpecialReadonlyCard')}\n${extractReplyDecl('herdrTarget')}\n${extractReplyDecl('useReply')}\n${extractReplyDecl('useConfirm')}\n${extractReplyDecl('ReplyDialog')}\nreturn { ReplyDialog, AgySpecialReadonlyCard }\n}`,
    )({
      React,
      Fragment: React.Fragment,
      ...hooks,
      t: i18n.t,
      ApiError: TestApiError,
      errorText: (e) => (e instanceof Error ? e.message : String(e)),
      keepShown: (s) => s,
      noteKeptScreen: () => {},
      clearKeptScreen: () => {},
      steadily: async (fn, _sc, b) => fn(b),
      api: async (method, path, body) => {
        calls.push({ method, path, body })
        if (method === 'GET' && path.endsWith('/screen')) return screenPayload
        return { ok: true }
      },
      isCorraldUnknownResult: () => false,
      isPaneOwnershipErrorCode: () => false,
      readSessionsNow: () => {},
      useToast: () => () => {},
      useWhenGone: () => ({ back() {}, gone() {} }),
      getReplyDraft: () => '',
      keepReplyDraft: () => {},
      normalizeInlineText: (s) => s,
      choices: () => [],
      asksQuestion: () => false,
      question: () => '',
      promptBlock: () => null,
      promptRegion: (text) => ({ lines: text.split('\n'), found: true }),
      trimPlainLines: (lines) => lines,
      screenColsOf: () => 80,
      ScreenText: ({ lines }) => React.createElement('span', null, lines.join('\n')),
      shownLines: 40,
      isTouchOnly: false,
      folds: () => false,
      isNonToolStartupMenu: () => false,
      terminalOnlyStartupReason: () => null,
      escActionOf: () => 'cancel',
      escActionLabel: () => 'Esc',
      codexAsk: () => null,
      codexMenu: () => null,
      codexOptions: () => [],
      codexQuestionKey: () => null,
      devinAsk: () => null,
      Dialog: ({ children }) => React.createElement('div', { 'data-dialog': '1' }, children),
      LoadError: () => React.createElement('div', { 'data-load-err': '1' }),
      MessageCircleReply: () => null,
      RotateCw: () => null,
      ShieldAlert: () => null,
      AgyProactiveFeedbackCard: agyCards.AgyProactiveFeedbackCard,
      AgyWorkspaceTrustCard: agyCards.AgyWorkspaceTrustCard,
      StartupUpdateSkipCard: agyCards.StartupUpdateSkipCard,
      ReadonlyApprovalCard: () => React.createElement('div', { 'data-readonly-generic': '1' }),
      shouldShowReadonlyApproval: () => true,
      extractAgySecurityWarning: () => '',
      isAgyWriteInOpen: () => false,
      isAgyIntermediateReply: () => false,
      isAskCooldownActive: () => false,
      classifyNotWaitingScreen: () => 'dismissed',
      choiceText: (l) => ({ text: l }),
      lasting: () => '',
      questionText: (q) => q,
      formatScreenSubagentHeading: () => '',
      askRefusalText: (e) => String(e),
      isRefusalRecorded: () => false,
      appendRefusalRecorded: (s) => s,
      codexAnswerWith: async () => {},
      MaybeAnswered: class {},
      CodexNotAsShown: class {},
      Asked: () => null,
    })

    const renderOnce = () => {
      cursor = 0
      pendingEffects.length = 0
      const tree = mod.ReplyDialog({
        sessionId: 'sess-rd',
        agent: { pane_id: 'w1:p9', agent: 'agy', title: 'demo', session: 'conv-rd' },
        onClose: () => {},
        onOpenTerminal: () => {},
      })
      for (const eff of pendingEffects.splice(0)) {
        effects[eff.i]?.cleanup?.()
        const cleanup = eff.fn()
        effects[eff.i] = { deps: eff.deps, cleanup: typeof cleanup === 'function' ? cleanup : undefined }
      }
      return tree
    }
    renderOnce()
    await Promise.resolve()
    await Promise.resolve()
    const tree = renderOnce()
    const specialEl = findEls(tree, (el) => el.type === mod.AgySpecialReadonlyCard)[0]
    assert.ok(specialEl, `expected AgySpecialReadonlyCard for ${screenPayload.approval_readonly_reason}`)
    // Render AgySpecialReadonlyCard directly through our hook runner to inspect its buttons & click handler.
    const cardRunner = makeHookRunner()
    const cardTree = cardRunner.render(() => mod.AgySpecialReadonlyCard(specialEl.props))
    for (const e of effects) e?.cleanup?.()
    return { cardTree, calls, specialEl }
  }

  for (const reason of ['subagent_detail', 'transcript_view']) {
    const { cardTree, calls } = await runSpecialCardDialog({
      text: 'detail screen',
      digest: 'd-sp',
      pid: 5150,
      start: 11223344,
      approval_readonly: true,
      approval_readonly_reason: reason,
      screen_digest: HEX16,
    })
    const closeBtn = findEls(cardTree, (el) => el.type === 'button' && el.props?.['data-close-dialog-reason'] === reason)[0]
    assert.ok(closeBtn, `P1-8: AgySpecialReadonlyCard must render close button for ${reason} when screen_digest + pid/start are present`)
    await closeBtn.props.onClick()
    const closePost = calls.find((c) => c.method === 'POST' && c.path.endsWith('/conversation/close-dialog'))
    assert.deepEqual(closePost, {
      method: 'POST',
      path: '/api/sessions/sess-rd/conversation/close-dialog',
      body: {
        pane: 'w1:p9',
        session: 'conv-rd',
        screen_digest: HEX16,
        pid: 5150,
        start: 11223344,
      },
    })
  }

  // Missing pid/start in herdr screen -> close button MUST be hidden.
  {
    const { cardTree } = await runSpecialCardDialog({
      text: 'detail screen without pid',
      digest: 'd-nopid',
      approval_readonly: true,
      approval_readonly_reason: 'subagent_detail',
      screen_digest: HEX16,
    })
    const closeBtns = findEls(cardTree, (el) => el.type === 'button' && !!el.props?.['data-close-dialog-reason'])
    assert.equal(closeBtns.length, 0, 'P1-8: close button must be hidden when herdr screen omits pid/start')
  }

  // subagent_view -> close button MUST be hidden even when screen_digest + pid/start are present.
  {
    const { cardTree } = await runSpecialCardDialog({
      text: 'subagent bot view',
      digest: 'd-view',
      pid: 5150,
      start: 11223344,
      approval_readonly: true,
      approval_readonly_reason: 'subagent_view',
      screen_digest: HEX16,
    })
    const closeBtns = findEls(cardTree, (el) => el.type === 'button' && !!el.props?.['data-close-dialog-reason'])
    assert.equal(closeBtns.length, 0, 'P1-8: AgySpecialReadonlyCard must hide close button for subagent_view')
  }
}

// ============================================================================
// 5. Headless Chrome multi-viewport (390 / 820 / 1280 / 1440 / 2560) x light/dark
//    geometric assertions + screenshot capture
// ============================================================================
function findChromium() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/google-chrome',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean)
  const pwCache = join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    try {
      for (const entry of readdirSync(pwCache).sort().reverse()) {
        if (entry.startsWith('chromium-')) {
          candidates.push(join(pwCache, entry, 'chrome-linux64', 'chrome'))
        } else if (entry.startsWith('chromium_headless_shell-')) {
          candidates.push(join(pwCache, entry, 'chrome-headless-shell-linux64', 'chrome-headless-shell'))
        }
      }
    } catch {}
  }
  return candidates.find((p) => existsSync(p))
}

// Minimal RFC 6455 text WebSocket fallback so Node 20 (without --experimental-websocket) can talk to local CDP.
function openCdpSocket(wsUrl) {
  if (typeof globalThis.WebSocket === 'function') {
    return new Promise((resolve, reject) => {
      const ws = new globalThis.WebSocket(wsUrl)
      ws.addEventListener(
        'open',
        () =>
          resolve({
            send: (str) => ws.send(str),
            onMessage: (fn) => ws.addEventListener('message', (ev) => fn(String(ev.data))),
            close: () => {
              try {
                ws.close()
              } catch {}
            },
          }),
        { once: true },
      )
      ws.addEventListener('error', (ev) => reject(new Error(`CDP WS error: ${ev?.message || 'error'}`)), { once: true })
    })
  }
  return new Promise((resolve, reject) => {
    const u = new URL(wsUrl)
    const key = randomBytes(16).toString('base64')
    const sock = net.createConnection({ host: u.hostname, port: Number(u.port) }, () => {
      sock.write(
        `GET ${u.pathname}${u.search} HTTP/1.1\r\n` +
          `Host: ${u.host}\r\n` +
          `Upgrade: websocket\r\n` +
          `Connection: Upgrade\r\n` +
          `Sec-WebSocket-Key: ${key}\r\n` +
          `Sec-WebSocket-Version: 13\r\n\r\n`,
      )
    })
    let upgraded = false
    let buf = Buffer.alloc(0)
    const listeners = []
    const send = (str) => {
      const payload = Buffer.from(str, 'utf8')
      const mask = randomBytes(4)
      let header
      if (payload.length < 126) {
        header = Buffer.alloc(2)
        header[0] = 0x81
        header[1] = 0x80 | payload.length
      } else if (payload.length < 65536) {
        header = Buffer.alloc(4)
        header[0] = 0x81
        header[1] = 0x80 | 126
        header.writeUInt16BE(payload.length, 2)
      } else {
        header = Buffer.alloc(10)
        header[0] = 0x81
        header[1] = 0x80 | 127
        header.writeBigUInt64BE(BigInt(payload.length), 2)
      }
      const masked = Buffer.alloc(payload.length)
      for (let i = 0; i < payload.length; i++) masked[i] = payload[i] ^ mask[i & 3]
      sock.write(Buffer.concat([header, mask, masked]))
    }
    let fragBuf = []
    const drainFrames = () => {
      while (buf.length >= 2) {
        const b0 = buf[0]
        const b1 = buf[1]
        const fin = (b0 & 0x80) !== 0
        const opcode = b0 & 0x0f
        const masked = (b1 & 0x80) !== 0
        let len = b1 & 0x7f
        let off = 2
        if (len === 126) {
          if (buf.length < 4) return
          len = buf.readUInt16BE(2)
          off = 4
        } else if (len === 127) {
          if (buf.length < 10) return
          len = Number(buf.readBigUInt64BE(2))
          off = 10
        }
        const maskLen = masked ? 4 : 0
        if (buf.length < off + maskLen + len) return
        let payload = buf.subarray(off + maskLen, off + maskLen + len)
        if (masked) {
          const m = buf.subarray(off, off + 4)
          payload = Buffer.from(payload)
          for (let i = 0; i < payload.length; i++) payload[i] ^= m[i & 3]
        }
        buf = buf.subarray(off + maskLen + len)
        if (opcode === 0x8) {
          sock.end()
          return
        }
        if (opcode === 0x9) continue
        if (opcode === 0x1 || opcode === 0x0) {
          fragBuf.push(payload)
          if (fin) {
            const text = Buffer.concat(fragBuf).toString('utf8')
            fragBuf = []
            for (const fn of listeners) fn(text)
          }
        }
      }
    }
    sock.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk])
      if (!upgraded) {
        const end = buf.indexOf('\r\n\r\n')
        if (end < 0) return
        const head = buf.subarray(0, end).toString('utf8')
        const expected = createHash('sha1').update(key + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11').digest('base64')
        if (!head.includes(expected)) {
          sock.destroy()
          return reject(new Error(`CDP WS handshake failed: ${head}`))
        }
        upgraded = true
        buf = buf.subarray(end + 4)
        resolve({
          send,
          onMessage: (fn) => listeners.push(fn),
          close: () => {
            try {
              sock.destroy()
            } catch {}
          },
        })
        drainFrames()
        return
      }
      drainFrames()
    })
    sock.on('error', (err) => {
      if (!upgraded) reject(err)
    })
  })
}

async function runMultiViewportBrowserAudit() {
  const bin = findChromium()
  assert.ok(bin, 'headless Chrome/Chromium binary required for multi-viewport visual audit')

  const customShotDir = process.env.CORRAL_SHOT_DIR?.trim()
  const shotDir = customShotDir || mkdtempSync(join(tmpdir(), 'corral-agy-cards-'))
  if (customShotDir) mkdirSync(shotDir, { recursive: true })

  const appCss = readSrc('../src/styles/app.css')
  const termCss = readSrc('../src/styles/terminal.css')

  const longPath =
    '/home/user/workspace/monorepo-service/packages/antigravity-agent-runtime/submodules/extremely-long-directory-segment-without-spaces-2026-12-23'

  i18n.setLang('zh-CN')
  const trustCardZh = renderToStaticMarkup(
    React.createElement(agyCards.AgyWorkspaceTrustCard, {
      workspacePath: longPath,
      trustDigest: HEX16,
      onSubmit: async () => {},
      onOpenTerminal: () => {},
    }),
  )
  const surveyCardZh = renderToStaticMarkup(
    React.createElement(agyCards.AgyProactiveFeedbackCard, {
      surveyDigest: HEX16,
      onSubmitChoice: async () => {},
      onOpenTerminal: () => {},
      aboveComposer: true,
    }),
  )
  const subagentDetailCardZh = `
    <div class="convo-ask convo-ask-ro" role="group" aria-label="正在查看子智能体详情" data-readonly-reason="subagent_detail">
      <div class="convo-ask-ro-head">
        <div class="convo-ask-q">${i18n.t('agy.view.subagentDetailTitle')}</div>
        <p class="convo-ask-ro-desc">${i18n.t('agy.view.subagentDetailDesc')}</p>
      </div>
      <div class="convo-ask-ro-actions">
        <button type="button" class="btn btn-primary convo-ask-ro-open" data-close-dialog-reason="subagent_detail">${i18n.t('agents.closeSubagentDetail')}</button>
        <button type="button" class="btn btn-ghost convo-ask-ro-open">${i18n.t('convo.openTerminal')}</button>
      </div>
    </div>`
  const transcriptViewCardZh = `
    <div class="convo-ask convo-ask-ro" role="group" aria-label="正在查看终端记录" data-readonly-reason="transcript_view">
      <div class="convo-ask-ro-head">
        <div class="convo-ask-q">${i18n.t('agy.view.transcriptTitle')}</div>
        <p class="convo-ask-ro-desc">${i18n.t('agy.view.transcriptDesc')}</p>
      </div>
      <div class="convo-ask-ro-actions">
        <button type="button" class="btn btn-primary convo-ask-ro-open" data-close-dialog-reason="transcript_view">${i18n.t('agents.closeTranscriptView')}</button>
        <button type="button" class="btn btn-ghost convo-ask-ro-open">${i18n.t('convo.openTerminal')}</button>
      </div>
    </div>`

  i18n.setLang('en')
  const trustCardEn = renderToStaticMarkup(
    React.createElement(agyCards.AgyWorkspaceTrustCard, {
      workspacePath: '/home/user/workspace/project-alpha',
      trustDigest: HEX16,
      onSubmit: async () => {},
      onOpenTerminal: () => {},
    }),
  )
  const surveyCardEn = renderToStaticMarkup(
    React.createElement(agyCards.AgyProactiveFeedbackCard, {
      surveyDigest: HEX16,
      onSubmitChoice: async () => {},
      onOpenTerminal: () => {},
      aboveComposer: true,
    }),
  )

  const makeHtml = (theme) => `<!doctype html>
<html lang="zh-CN" data-theme="${theme}">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>AGY Cards Audit (${theme})</title>
<style>
${appCss}
${termCss}
:root {
  --font-ui: "Inter", "Noto Sans CJK SC", system-ui, sans-serif;
  --font-mono: "JetBrains Mono", "Noto Sans Mono CJK SC", monospace;
}
html, body {
  margin: 0;
  padding: 0;
  width: 100%;
  min-height: 100%;
  overflow-x: hidden;
  background: var(--term-chrome);
}
.term-root {
  display: block;
  min-height: 100vh;
  background: var(--term-chrome);
  color: var(--term-fg);
  padding: 16px;
  box-sizing: border-box;
}
.audit-col {
  width: 100%;
  max-width: 780px;
  margin: 0 auto;
  display: flex;
  flex-direction: column;
  gap: 16px;
}
.audit-sec-title {
  margin: 0;
  font-size: var(--fs-note);
  line-height: var(--lh-note);
  font-weight: 600;
  color: var(--term-fg-3);
}
</style>
</head>
<body>
<div class="term-root ${theme === 'dark' ? 'dark' : 'light'}">
  <div class="audit-col" id="audit-col">
    <p class="audit-sec-title">ZH — Workspace Trust (Long Path)</p>
    ${trustCardZh}
    <p class="audit-sec-title">ZH — Proactive Feedback Skip Card</p>
    ${surveyCardZh}
    <p class="audit-sec-title">ZH — Subagent Detail &amp; Transcript View Cards</p>
    ${subagentDetailCardZh}
    ${transcriptViewCardZh}
    <p class="audit-sec-title">EN — Workspace Trust &amp; Feedback Cards</p>
    ${trustCardEn}
    ${surveyCardEn}
  </div>
</div>
</body>
</html>`

  const server = http.createServer((req, res) => {
    const u = new URL(req.url, 'http://127.0.0.1')
    const theme = u.searchParams.get('theme') === 'dark' ? 'dark' : 'light'
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' })
    res.end(makeHtml(theme))
  })
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port

  const cacheBase = join(webDir, 'node_modules', '.cache', 'agy-notion-cards-audit')
  mkdirSync(cacheBase, { recursive: true })
  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
  const cdpPort = 19222 + Math.floor(Math.random() * 10000)

  const chrome = spawn(
    bin,
    [
      ...testBrowserFlags,
      '--headless=new',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      '--lang=zh-CN',
      `--remote-debugging-port=${cdpPort}`,
      `--user-data-dir=${userDataDir}`,
      'about:blank',
    ],
    { detached: true, stdio: ['ignore', 'ignore', 'pipe'] },
  )

  let ws = null
  try {
    const target = await waitPageTarget(cdpPort, 25000)
    ws = await openCdpSocket(target.webSocketDebuggerUrl)

    let msgId = 0
    const pending = new Map()
    ws.onMessage((raw) => {
      const m = JSON.parse(raw)
      if (m.id && pending.has(m.id)) {
        const { res, rej } = pending.get(m.id)
        pending.delete(m.id)
        if (m.error) rej(new Error(m.error.message || JSON.stringify(m.error)))
        else res(m.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = ++msgId
        pending.set(id, { res, rej })
        ws.send(JSON.stringify({ id, method, params }))
      })

    const evalJson = async (expr) => {
      const out = await cdp('Runtime.evaluate', {
        expression: expr,
        awaitPromise: true,
        returnByValue: true,
      })
      if (out.exceptionDetails) {
        throw new Error(out.exceptionDetails.text || JSON.stringify(out.exceptionDetails))
      }
      return out.result?.value
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')

    const widths = [390, 820, 1280, 1440, 2560]
    const themes = ['light', 'dark']

    for (const theme of themes) {
      await cdp('Emulation.setEmulatedMedia', {
        features: [{ name: 'prefers-color-scheme', value: theme }],
      })
      for (const width of widths) {
        const height = width <= 390 ? 1800 : 1550
        await cdp('Emulation.setDeviceMetricsOverride', {
          width,
          height,
          deviceScaleFactor: 2,
          mobile: width <= 430,
        })
        await cdp('Page.navigate', { url: `http://127.0.0.1:${port}/?theme=${theme}` })
        await waitViewportReady(evalJson, width, height, { mobile: width <= 430 })
        await evalJson('document.fonts.ready.then(() => true)')

        const geom = await evalJson(`(() => {
          const vw = window.innerWidth;
          const docOverflow = document.documentElement.scrollWidth > vw + 1;
          const cards = [...document.querySelectorAll('[data-card-kind], [data-readonly-reason]')];
          const cardChecks = cards.map((el, idx) => {
            const r = el.getBoundingClientRect();
            const cs = getComputedStyle(el);
            const borderLeft = parseFloat(cs.borderLeftWidth || '0');
            const btns = [...el.querySelectorAll('button')];
            const btnRects = btns.map((b) => {
              const br = b.getBoundingClientRect();
              return { text: b.textContent.trim(), x: br.left, y: br.top, w: br.width, h: br.height, r: br.right, b: br.bottom };
            });
            // Check pairwise overlap among buttons inside the same card
            let btnOverlap = false;
            for (let i = 0; i < btnRects.length; i++) {
              for (let j = i + 1; j < btnRects.length; j++) {
                const a = btnRects[i], b = btnRects[j];
                const ox = Math.min(a.r, b.r) - Math.max(a.x, b.x);
                const oy = Math.min(a.b, b.b) - Math.max(a.y, b.y);
                if (ox > 1 && oy > 1) btnOverlap = true;
              }
            }
            // Check same-row buttons in .convo-agy-survey-acts or .convo-ask-ro-actions have equal height
            let sameRowHeightMismatch = false;
            const actRow = el.querySelector('.convo-agy-survey-acts, .convo-ask-ro-actions');
            if (actRow) {
              const rowBtns = [...actRow.querySelectorAll('button')].map((b) => b.getBoundingClientRect());
              for (let i = 0; i < rowBtns.length; i++) {
                for (let j = i + 1; j < rowBtns.length; j++) {
                  if (Math.abs(rowBtns[i].top - rowBtns[j].top) < 4 && Math.abs(rowBtns[i].height - rowBtns[j].height) > 1.5) {
                    sameRowHeightMismatch = true;
                  }
                }
              }
            }
            const pathEl = el.querySelector('.convo-agy-trust-path');
            const pathOverflow = pathEl
              ? pathEl.getBoundingClientRect().right > r.right + 1 || pathEl.scrollWidth > pathEl.clientWidth + 1
              : false;
            const kind = el.getAttribute('data-card-kind') || el.getAttribute('data-readonly-reason');
            return {
              idx,
              kind,
              left: r.left,
              right: r.right,
              top: r.top,
              bottom: r.bottom,
              width: r.width,
              height: r.height,
              overflowRight: r.right > vw + 1,
              borderLeft,
              btnCount: btns.length,
              btnOverlap,
              sameRowHeightMismatch,
              pathOverflow,
              minBtnHeight: Math.min(...btnRects.map((x) => x.h)),
            };
          });
          // Check cards do not vertically overlap each other
          let cardOverlap = false;
          for (let i = 0; i < cardChecks.length - 1; i++) {
            if (cardChecks[i].bottom > cardChecks[i + 1].top + 1) cardOverlap = true;
          }
          return { vw, docOverflow, cardCount: cards.length, cardOverlap, cardChecks };
        })()`)

        assert.equal(geom.docOverflow, false, `${width}px ${theme}: document horizontal overflow detected`)
        assert.equal(geom.cardCount, 6, `${width}px ${theme}: expected 6 rendered audit cards`)
        assert.equal(geom.cardOverlap, false, `${width}px ${theme}: cards must not overlap`)
        for (const c of geom.cardChecks) {
          assert.equal(c.overflowRight, false, `${width}px ${theme} card ${c.kind}: right overflow`)
          assert.equal(c.pathOverflow, false, `${width}px ${theme} card ${c.kind}: monospace workspace_path overflow`)
          assert.equal(c.btnOverlap, false, `${width}px ${theme} card ${c.kind}: buttons overlap`)
          assert.equal(c.sameRowHeightMismatch, false, `${width}px ${theme} card ${c.kind}: same-row button height mismatch`)
          assert.ok(c.borderLeft <= 1.5, `${width}px ${theme} card ${c.kind}: forbidden left-edge bar (${c.borderLeft}px)`)
          assert.ok(c.minBtnHeight >= 29, `${width}px ${theme} card ${c.kind}: button too short (${c.minBtnHeight}px)`)
        }

        // Capture full-page PNG screenshot for visual inspection
        const shot = await cdp('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true })
        const outPath = join(shotDir, `agy-cards-${width}-${theme}.png`)
        writeFileSync(outPath, Buffer.from(shot.data, 'base64'))
      }
    }
  } finally {
    try {
      ws?.close()
    } catch {}
    await stopProcessGroup(chrome)
    await closeHttpServer(server)
    try {
      rmSync(userDataDir, { recursive: true, force: true })
    } catch {}
    if (!customShotDir) {
      try {
        rmSync(shotDir, { recursive: true, force: true })
      } catch {}
    }
  }
}

await runMultiViewportBrowserAudit()
console.log('test-agy-notion-cards.mjs: all unit, contract, and 5-width x 2-theme visual geometry checks passed')
