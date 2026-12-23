// Comprehensive unit + headless Chrome multi-viewport geometry & screenshot test
// for Antigravity CLI Notion blockers (#1 WorkspaceTrustCard, #3 ProactiveFeedbackCard,
// P1 screen_digest closeDialog, subagent_detail/transcript_view split, and agySlash aliases).

import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import http from 'node:http'
import { homedir } from 'node:os'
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
  assert.match(sendView.viewRefusal('proactive_feedback') ?? '', /跳过评价/)
  assert.match(sendView.viewRefusal('subagent_detail') ?? '', /返回主对话（Esc）/)
  assert.match(sendView.viewRefusal('transcript_view') ?? '', /退出记录浏览（Esc）/)
  assert.equal(sendView.needsTerminalActionOnSendError('proactive_feedback'), false)
  assert.equal(sendView.needsTerminalActionOnSendError('subagent_detail'), true)
  assert.equal(sendView.needsTerminalActionOnSendError('transcript_view'), true)
  assert.equal(busyCode.isNothingPressedCode('proactive_feedback'), true)
  assert.equal(busyCode.isNothingPressedCode('subagent_detail'), true)
  assert.equal(busyCode.isNothingPressedCode('transcript_view'), true)

  i18n.setLang('en')
  assert.match(sendView.viewRefusal('proactive_feedback') ?? '', /Skip prompt/)
  assert.match(sendView.viewRefusal('subagent_detail') ?? '', /Return to main chat \(Esc\)/)
  assert.match(sendView.viewRefusal('transcript_view') ?? '', /Exit transcript view \(Esc\)/)
}

// ============================================================================
// 4. Interactive behavior of AgyWorkspaceTrustCard & AgyProactiveFeedbackCard
// ============================================================================
function makeHookRunner() {
  const states = []
  const refs = []
  let sIdx = 0
  let rIdx = 0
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
    useEffect() {},
  }
  return {
    render(fn) {
      sIdx = 0
      rIdx = 0
      globalThis.__TEST_HOOKS__ = hooks
      try {
        return fn()
      } finally {
        globalThis.__TEST_HOOKS__ = null
      }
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
    workspacePath: '/home/ihainan/shared/Projects/AI/Corral',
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

// 4b. AgyProactiveFeedbackCard: ONLY Skip + Open terminal (ZERO 1/2/3 rating buttons!), double-click lock, 409 refresh
{
  i18n.setLang('zh-CN')
  const htmlZh = renderToStaticMarkup(
    React.createElement(agyCards.AgyProactiveFeedbackCard, {
      surveyDigest: HEX16,
      onDismiss: async () => {},
      onOpenTerminal: () => {},
      aboveComposer: true,
    }),
  )
  assert.match(htmlZh, /Antigravity CLI 正在询问使用体验评价/)
  assert.match(htmlZh, /跳过评价/)
  assert.match(htmlZh, /打开终端/)
  assert.doesNotMatch(htmlZh, /\[1\]|\[2\]|\[3\]|\bGood\b|\bFine\b|\bBad\b/, 'MUST NEVER expose 1/2/3 rating controls')

  i18n.setLang('en')
  const htmlEn = renderToStaticMarkup(
    React.createElement(agyCards.AgyProactiveFeedbackCard, {
      surveyDigest: HEX16,
      onDismiss: async () => {},
      onOpenTerminal: () => {},
      aboveComposer: true,
    }),
  )
  assert.match(htmlEn, /Antigravity CLI is asking for experience feedback/)
  assert.match(htmlEn, /Skip prompt/)
  assert.match(htmlEn, /Open terminal/)
  assert.doesNotMatch(htmlEn, /\[1\]|\[2\]|\[3\]|\bGood\b|\bFine\b|\bBad\b/, 'MUST NEVER expose 1/2/3 rating controls')

  const runner = makeHookRunner()
  let dismissCalls = 0
  let refreshCount = 0
  let resolveDismiss
  const props = {
    surveyDigest: HEX16,
    onDismiss: () => {
      dismissCalls++
      return new Promise((r, rej) => {
        resolveDismiss = { r, rej }
      })
    },
    onOpenTerminal: () => {},
    onRefresh: () => {
      refreshCount++
    },
  }
  const tree0 = runner.render(() => agyCards.AgyProactiveFeedbackCard(props))
  const btns = findEls(tree0, (el) => el.type === 'button')
  assert.equal(btns.length, 2, 'survey card must only render Skip prompt + Open terminal buttons')
  const skipBtn = btns.find((b) => b.props['data-survey-action'] === 'skip')
  assert.ok(skipBtn)
  const p = skipBtn.props.onClick()
  skipBtn.props.onClick()
  assert.equal(dismissCalls, 1, 'double-click during dismiss must be ignored')
  resolveDismiss.rej(new TestApiError(409, 'screen_changed', 'changed'))
  await p
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(refreshCount, 1, '409 screen_changed on survey dismiss must auto-refresh')
}

// 4c. Source contract wiring checks in ReplyDialog.tsx and AgentsChat.tsx
{
  const replySrc = readSrc('../src/terminal/ReplyDialog.tsx')
  const chatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(replySrc, /\/agy-trust/, 'ReplyDialog must wire /conversation/agy-trust')
  assert.match(replySrc, /\/agy-dismiss-survey/, 'ReplyDialog must wire /conversation/agy-dismiss-survey')
  assert.match(replySrc, /screen\.prompt_kind === 'agy_workspace_trust'/, 'ReplyDialog must check prompt_kind === agy_workspace_trust')
  assert.match(replySrc, /screen\.proactive_feedback === true/, 'ReplyDialog must check proactive_feedback === true')
  assert.match(replySrc, /readonlyReason === 'subagent_detail' \|\| readonlyReason === 'transcript_view'/, 'ReplyDialog modal must split subagent_detail and transcript_view')
  assert.match(replySrc, /inlineReadonlyReason === 'subagent_detail' \|\| inlineReadonlyReason === 'transcript_view'/, 'InlineReply must split subagent_detail and transcript_view')
  assert.match(chatSrc, /\/conversation\/agy-trust/, 'AgentsChat must wire /conversation/agy-trust')
  assert.match(chatSrc, /\/conversation\/agy-dismiss-survey/, 'AgentsChat must wire /conversation/agy-dismiss-survey')
  assert.match(chatSrc, /screen_digest:\s*screenDigest/, 'AgentsChat closeDialog must forward screen_digest')
  assert.match(chatSrc, /closeMenuButtonLabelKey\(activeBlocker\?\.reason\)/, 'AgentsChat must use semantic Esc button label for subagent_detail / transcript_view')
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

async function runMultiViewportBrowserAudit() {
  const bin = findChromium()
  assert.ok(bin, 'headless Chrome/Chromium binary required for multi-viewport visual audit')

  const shotsDir = '/home/ihainan/tmp/corral-devtools/shots/notion-agy-web'
  mkdirSync(shotsDir, { recursive: true })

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
      onDismiss: async () => {},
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
      onDismiss: async () => {},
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
    ws = new WebSocket(target.webSocketDebuggerUrl)
    await new Promise((resolveOpen, rejectOpen) => {
      ws.addEventListener('open', resolveOpen, { once: true })
      ws.addEventListener('error', rejectOpen, { once: true })
    })

    let msgId = 0
    const pending = new Map()
    ws.addEventListener('message', (ev) => {
      const m = JSON.parse(String(ev.data))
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
        const outPath = join(shotsDir, `agy-cards-${width}-${theme}.png`)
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
  }
}

await runMultiViewportBrowserAudit()
console.log('test-agy-notion-cards.mjs: all unit, contract, and 5-width x 2-theme visual geometry checks passed')
