// Unit tests for Antigravity CLI Wave 3 polish:
// 1. `splitCarouselSlides` and `<Markdown>` ````carousel rendering + interactive slide navigation.
// 2. `<SwarmCard>`, `shouldShowSwarmCard`, and `swarm`/`swarm_wait` tool verb + icon mappings.
// 3. Antigravity message-level `/rewind` picker shortcut (`rewindPanel={true}`) labels, hints, and wiring.

import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from 'node:fs'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'
import { appDist } from './app-dist.mjs'
import { testBrowserFlags, waitPageTarget } from './cdp-target.mjs'

globalThis.__TEST_REACT__ = React
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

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
  const withReact = isJsx ? `import React from '${replacements.react}';\n${js}` : js
  return `data:text/javascript;base64,${Buffer.from(withReact).toString('base64')}`
}

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const Component = React.Component
export const createContext = React.createContext
export const Fragment = React.Fragment
export const useContext = (...a) => (globalThis.__TEST_HOOKS__?.useContext ? globalThis.__TEST_HOOKS__.useContext(...a) : React.useContext(...a))
export const useEffect = (...a) => (globalThis.__TEST_HOOKS__?.useEffect ? globalThis.__TEST_HOOKS__.useEffect(...a) : React.useEffect(...a))
export const useLayoutEffect = (...a) => (globalThis.__TEST_HOOKS__?.useLayoutEffect ? globalThis.__TEST_HOOKS__.useLayoutEffect(...a) : React.useLayoutEffect(...a))
export const useRef = (...a) => (globalThis.__TEST_HOOKS__?.useRef ? globalThis.__TEST_HOOKS__.useRef(...a) : React.useRef(...a))
export const useState = (...a) => (globalThis.__TEST_HOOKS__?.useState ? globalThis.__TEST_HOOKS__.useState(...a) : React.useState(...a))
export default React
`,
).toString('base64')}`

const lucideStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
function mk(name) { const C = () => React.createElement('svg', { 'data-icon': name }); C.displayName = name; return C }
export const Check = mk('Check')
export const ChevronLeft = mk('ChevronLeft')
export const ChevronRight = mk('ChevronRight')
export const Activity = mk('Activity')
export const AppWindow = mk('AppWindow')
export const Bot = mk('Bot')
export const Brain = mk('Brain')
export const CalendarClock = mk('CalendarClock')
export const CircleStop = mk('CircleStop')
export const Eye = mk('Eye')
export const FilePenLine = mk('FilePenLine')
export const FileText = mk('FileText')
export const Globe = mk('Globe')
export const Hourglass = mk('Hourglass')
export const Keyboard = mk('Keyboard')
export const Lightbulb = mk('Lightbulb')
export const ListChecks = mk('ListChecks')
export const Target = mk('Target')
export const ListTodo = mk('ListTodo')
export const MessageCircleQuestionMark = mk('MessageCircleQuestionMark')
export const MousePointerClick = mk('MousePointerClick')
export const Plug = mk('Plug')
export const Radar = mk('Radar')
export const Search = mk('Search')
export const Send = mk('Send')
export const Sparkles = mk('Sparkles')
export const SquarePen = mk('SquarePen')
export const Terminal = mk('Terminal')
export const Users = mk('Users')
export const Wrench = mk('Wrench')
`,
).toString('base64')}`

const storageStubUrl = 'data:text/javascript,export const local = { get: () => null, set: () => {}, del: () => {} }'
const i18nUrl = loadTs('../src/i18n.ts', { './storage': storageStubUrl })
const codeStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export function Code({ text, lang }) { return React.createElement('code', { 'data-lang': lang }, text) }
`,
).toString('base64')}`
const linkPolicyUrl = loadTs('../src/linkPolicy.ts')
const routerStubUrl = `data:text/javascript;base64,${Buffer.from('export function navigate() {}').toString('base64')}`
const appLinkUrl = loadTs(
  '../src/components/AppLink.tsx',
  { react: reactStubUrl, '../linkPolicy': linkPolicyUrl, '../router': routerStubUrl },
  true,
)
const htmlSanitizeUrl = loadTs('../src/terminal/htmlSanitize.ts')
const markdownUrl = loadTs(
  '../src/terminal/markdown.tsx',
  {
    react: reactStubUrl,
    './Code': codeStubUrl,
    '../i18n': i18nUrl,
    'lucide-react': lucideStubUrl,
    '../components/AppLink': appLinkUrl,
    '../linkPolicy': linkPolicyUrl,
    './htmlSanitize': htmlSanitizeUrl,
  },
  true,
)

const rewindUrl = loadTs('../src/terminal/rewindFiles.ts')
const shellCardUrl = loadTs('../src/terminal/shellCard.ts')
const activeStepUrl = loadTs('../src/terminal/activeStep.ts')
const convoItemsUrl = loadTs('../src/terminal/convoItems.ts', {
  '../i18n': i18nUrl,
  './rewindFiles': rewindUrl,
  './shellCard': shellCardUrl,
  './activeStep': activeStepUrl,
})
const stepIconsUrl = loadTs(
  '../src/terminal/stepIcons.tsx',
  {
    react: reactStubUrl,
    'lucide-react': lucideStubUrl,
    './convoItems': convoItemsUrl,
  },
  true,
)
const swarmCardUrl = loadTs(
  '../src/terminal/SwarmCard.tsx',
  {
    react: reactStubUrl,
    '../i18n': i18nUrl,
  },
  true,
)
const draftCardUrl = loadTs(
  '../src/terminal/DraftCard.tsx',
  {
    react: reactStubUrl,
    '../i18n': i18nUrl,
  },
  true,
)

const i18n = await import(i18nUrl)
const { Markdown, splitCarouselSlides } = await import(markdownUrl)
const convoItems = await import(convoItemsUrl)
const stepIcons = await import(stepIconsUrl)
const { SwarmCard, shouldShowSwarmCard } = await import(swarmCardUrl)
const { DraftCard } = await import(draftCardUrl)

// 1. splitCarouselSlides unit tests
{
  const slides = splitCarouselSlides([
    '',
    '### Slide One',
    '```markdown',
    'Example delimiter inside code fence:',
    '<!-- slide -->',
    '```',
    '',
    '<!-- slide -->',
    '',
    '   ',
    '<!-- slide -->',
    'Slide Two body',
    '~~~md',
    '<!-- slide -->',
    '~~~',
    '<!-- SLIDE title="third" -->',
    'Slide Three body',
    '',
  ])
  assert.equal(slides.length, 3, 'must split into 3 non-empty slides while ignoring fenced <!-- slide -->')
  assert.equal(slides[0][0], '### Slide One')
  assert.ok(slides[0].includes('<!-- slide -->'), 'fenced <!-- slide --> must stay inside slide 1')
  assert.equal(slides[1][0], 'Slide Two body')
  assert.ok(slides[1].includes('<!-- slide -->'), 'tilde-fenced <!-- slide --> must stay inside slide 2')
  assert.deepEqual(slides[2], ['Slide Three body'])

  assert.deepEqual(splitCarouselSlides(['', '<!-- slide -->', '   ']), [], 'blank-only slides return []')

  // CommonMark fence boundary cases (P2-1):
  // - backtick line with backtick in info string (inline code like ```foo```) must NOT open a fence
  // - closing fence with 4 leading spaces or trailing non-space text must NOT close an open fence
  const cmSlides = splitCarouselSlides([
    '```inline code```',
    '<!-- slide -->',
    'Second slide',
    '```js',
    '    ```',
    '``` trailing',
    '<!-- slide -->',
    '```',
    '<!-- slide -->',
    'Third slide',
  ])
  assert.equal(cmSlides.length, 3, 'CommonMark fence edge cases must split into 3 slides')
  assert.deepEqual(cmSlides[0], ['```inline code```'])
  assert.ok(cmSlides[1].includes('<!-- slide -->'), 'non-closing fences must keep <!-- slide --> inside slide 2 code block')
  assert.deepEqual(cmSlides[2], ['Third slide'])
}

// 2. <Markdown> renders ````carousel into .md-carousel with count, nested code block, and interactive navigation
{
  i18n.setLang('zh-CN')
  const md = [
    '````carousel',
    '第一页说明',
    '',
    '```python',
    'print("slide 1")',
    '```',
    '<!-- slide -->',
    '第二页说明',
    '<!-- slide -->',
    '第三页说明',
    '````',
  ].join('\n')

  let copied = ''
  const html = renderToStaticMarkup(
    React.createElement(Markdown, {
      text: md,
      onCopyCode: (s) => {
        copied = s
      },
      copyLabel: '自定义复制',
    }),
  )
  assert.match(html, /class="md-carousel"/, 'must render .md-carousel container')
  assert.match(html, /role="region"/, 'must have region role')
  assert.match(html, /aria-roledescription="carousel"/, 'must have carousel roledescription')
  assert.match(html, /data-carousel-count=""[^>]*>1 \/ 3</, 'must show 1 / 3 counter')
  assert.match(html, /class="md-carousel-copy"[^>]*>自定义复制</, 'P2-2: .md-carousel-copy must respect custom copyLabel prop')
  assert.match(html, /第一页说明/, 'must render slide 1 prose')
  assert.match(html, /data-lang="python"/, 'must render nested python code block')
  assert.doesNotMatch(html, /第二页说明/, 'must not render inactive slide 2')

  // Interactive test using minimal stateful hook runner to click Next and Copy.
  let stateVal = 0
  const setState = (v) => {
    stateVal = typeof v === 'function' ? v(stateVal) : v
  }
  const origHooks = globalThis.__TEST_HOOKS__
  function renderTree(node) {
    if (node == null || typeof node !== 'object') return node
    if (Array.isArray(node)) return node.map(renderTree)
    if (!React.isValidElement(node)) return node
    if (typeof node.type === 'function') {
      return renderTree(node.type(node.props))
    }
    if (node.props && node.props.children !== undefined) {
      const children = renderTree(node.props.children)
      return Array.isArray(children)
        ? React.cloneElement(node, {}, ...children)
        : React.cloneElement(node, {}, children)
    }
    return node
  }
  function findButtons(node, out = []) {
    if (node == null || typeof node !== 'object') return out
    if (Array.isArray(node)) {
      for (const c of node) findButtons(c, out)
      return out
    }
    if (!React.isValidElement(node)) return out
    if (node.type === 'button') out.push(node)
    if (node.props?.children !== undefined) findButtons(node.props.children, out)
    return out
  }
  try {
    globalThis.__TEST_HOOKS__ = {
      useState: (init) => [stateVal, setState],
      useRef: (init) => ({ current: init }),
      useContext: (ctx) => ctx._currentValue,
      useEffect: () => {},
      useLayoutEffect: () => {},
    }
    const el1 = renderTree(
      React.createElement(Markdown, {
        text: md,
        onCopyCode: (s) => {
          copied = s
        },
        copyLabel: '复制',
      }),
    )
    const btns1 = findButtons(el1)
    const nextBtn = btns1.find((b) => b.props['aria-label'] === '下一页')
    assert.ok(nextBtn, 'must render Next slide button')
    nextBtn.props.onClick()
    assert.equal(stateVal, 1, 'clicking Next must advance slide index to 1')

    const el2 = renderTree(
      React.createElement(Markdown, {
        text: md,
        onCopyCode: (s) => {
          copied = s
        },
        copyLabel: '复制',
      }),
    )
    const html2 = renderToStaticMarkup(el2)
    assert.match(html2, /data-carousel-count=""[^>]*>2 \/ 3</, 'counter must update to 2 / 3')
    assert.match(html2, /第二页说明/, 'slide 2 content must render after Next')
    const copyBtn = findButtons(el2).find((b) => b.props.className === 'md-carousel-copy')
    assert.ok(copyBtn, 'must render slide copy button')
    copyBtn.props.onClick()
    assert.equal(copied, '第二页说明', 'copy button must copy current slide raw markdown')
  } finally {
    globalThis.__TEST_HOOKS__ = origHooks
  }
}

// 3. SwarmCard, shouldShowSwarmCard, and swarm/swarm_wait verb + icon tests
{
  assert.equal(shouldShowSwarmCard(undefined), false)
  assert.equal(shouldShowSwarmCard({ action: 'status' }), false, 'empty status without members should not show card')
  assert.equal(shouldShowSwarmCard({ action: 'models' }), false, 'models without members should not show card')
  assert.equal(shouldShowSwarmCard({ action: 'add' }), false, 'add with no args and no members must not render empty card')
  assert.equal(shouldShowSwarmCard({ action: 'kill' }), false, 'kill with no args and no members must not render empty card')
  assert.equal(shouldShowSwarmCard({ action: 'add', name: 'reviewer' }), true)
  assert.equal(shouldShowSwarmCard({ action: 'title', title: 'Audit' }), true)
  assert.equal(shouldShowSwarmCard({ action: 'model', name: 'reviewer-1', model: 'pro' }), true)
  assert.equal(shouldShowSwarmCard({ action: 'kill', name: 'reviewer-1' }), true)
  assert.equal(
    shouldShowSwarmCard({ action: 'status', members: [{ name: 'reviewer-1', state: 'working' }] }),
    true,
  )

  i18n.setLang('zh-CN')
  assert.equal(convoItems.toolVerbLabel('swarm'), '协作群')
  assert.equal(convoItems.toolVerbLabel('swarm_wait'), '等待协作群')
  assert.equal(convoItems.toolRunningVerbLabel('swarm'), '正在操作协作群')
  assert.equal(convoItems.toolRunningVerbLabel('swarm_wait'), '正在等待协作群')
  assert.equal(stepIcons.stepIcon({ name: 'swarm' }).displayName, 'Users')
  assert.equal(stepIcons.stepIcon({ name: 'swarm_wait' }).displayName, 'Users')
  for (const lang of ['zh-CN', 'en']) {
    i18n.setLang(lang)
    for (const verb of ['swarm', 'swarmWait']) {
      const entry = convoItems.VERB_SAID[verb]
      assert.ok(entry && entry.v && entry.live && entry.ing, `VERB_SAID.${verb} complete`)
      for (const k of [entry.v, entry.live, entry.ing]) {
        assert.notEqual(i18n.t(k), k, `missing ${lang} i18n key ${k}`)
      }
      assert.ok(!i18n.t(entry.ing).includes('{s}'), `VERB_SAID.${verb}.ing must not contain {s}`)
    }
  }
  i18n.setLang('zh-CN')

  const addHtml = renderToStaticMarkup(
    React.createElement(SwarmCard, {
      swarm: {
        action: 'add',
        name: 'reviewer',
        count: 3,
        model: 'gemini-4-neon-high',
        workspace: 'share',
        fork: 'coordinator',
        brief: 'Review auth and billing regressions.',
        tasks: ['auth', 'billing', 'search'],
      },
    }),
  )
  assert.match(addHtml, /class="convo-swarm-card"/)
  assert.match(addHtml, /新增成员/)
  assert.match(addHtml, /reviewer ×3/)
  assert.match(addHtml, /gemini-4-neon-high/)
  assert.match(addHtml, /工作区 share/)
  assert.match(addHtml, /分支自 coordinator/)
  assert.match(addHtml, /Review auth and billing regressions\./)
  assert.match(addHtml, /billing/)

  const statusHtml = renderToStaticMarkup(
    React.createElement(SwarmCard, {
      swarm: {
        action: 'status',
        title: 'Release Audit',
        members: [
          { name: 'coordinator', model: 'gemini-4-neon-high', state: 'working' },
          { name: 'reviewer-1', model: 'gemini-4-neon', state: 'waiting' },
          { name: 'reviewer-2', state: 'stopped' },
          { name: 'reviewer-3', state: 'killed' },
        ],
      },
    }),
  )
  assert.match(statusHtml, /看板状态/)
  assert.match(statusHtml, /Release Audit/)
  assert.match(statusHtml, /工作中/)
  assert.match(statusHtml, /等待中/)
  assert.match(statusHtml, /已停止/)
  assert.match(statusHtml, /已结束/)
  assert.match(statusHtml, /convo-swarm-dot is-working/)
  assert.match(statusHtml, /convo-swarm-dot is-waiting/)
  assert.match(statusHtml, /convo-swarm-dot is-killed/)

  i18n.setLang('en')
  assert.equal(convoItems.toolVerbLabel('swarm'), 'Swarm')
  assert.equal(convoItems.toolVerbLabel('swarm_wait'), 'Wait for swarm')
  const statusEn = renderToStaticMarkup(
    React.createElement(SwarmCard, {
      swarm: { action: 'status', members: [{ name: 'reviewer-1', state: 'working' }] },
    }),
  )
  assert.match(statusEn, /Roster status/)
  assert.match(statusEn, /Working/)
}

// 4. Antigravity message-level `/rewind` picker shortcut (`rewindPanel={true}`)
{
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('rewind.openPanel'), '回退面板…')
  assert.match(i18n.t('rewind.openPanelHint'), /\/rewind/)
  assert.equal(i18n.t('rewind.openPanelOnlyIdle'), '智能体空闲时才能打开回退面板')
  assert.equal(i18n.t('rewind.at'), '回到这里')

  i18n.setLang('en')
  assert.equal(i18n.t('rewind.openPanel'), 'Rewind picker…')
  assert.match(i18n.t('rewind.openPanelHint'), /\/rewind/)
  assert.equal(i18n.t('rewind.openPanelOnlyIdle'), 'Wait until the agent is idle to open the rewind picker')
  assert.equal(i18n.t('rewind.at'), 'Rewind here')

  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convoSrc, /rewindPanel\?:\s*boolean/, 'Conversation must accept rewindPanel prop')
  assert.match(
    convoSrc,
    /const RewindAtOf = createContext<\{\s*idle:\s*boolean;\s*go:\s*\(e:\s*ConvoEntry,\s*text:\s*string\)\s*=>\s*void;\s*panel\?:\s*boolean\s*\}\s*\|\s*undefined>/,
    'RewindAtOf must carry panel flag',
  )
  assert.match(
    convoSrc,
    /rewind\?\.panel \? t\('rewind\.openPanel'\) : t\('rewind\.at'\)/,
    'MetaActs must switch label based on rewind.panel',
  )
  assert.match(
    convoSrc,
    /rewind\.disabled[\s\S]*?t\('rewind\.openPanelOnlyIdle'\)[\s\S]*?t\('rewind\.openPanelHint'\)/,
    'MetaActs must switch idle/busy hints for rewindPanel',
  )
  assert.match(convoSrc, /shouldShowSwarmCard\(tool\.swarm\)\s*&&\s*<SwarmCard swarm=\{tool\.swarm\} \/>/, 'ToolRow must render SwarmCard')

  const chatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(
    chatSrc,
    /rewindPanel=\{!isExitedRow && convo\.bind\?\.agent === 'agy' && !!convo\.bind\.session && convo\.bind\.session !== NO_SESSION\}/,
    'AgentsChat must pass rewindPanel={true} for live non-NO_SESSION bound agy sessions',
  )
  assert.match(
    chatSrc,
    /convo\.bind\?\.agent === 'agy' && convo\.bind\.session && convo\.bind\.session !== NO_SESSION[\s\S]*?sendMessage\('\/rewind',\s*\{\s*fromComposer:\s*false,\s*putBackOnFail:\s*false,\s*queueIfBusy:\s*false\s*\}\)/,
    'AgentsChat must dispatch /rewind without touching composer draft or duplicating toast',
  )
  assert.match(
    chatSrc,
    /rewindIdle=\{isRewindIdle\(agent,\s*cur\.row\?\.status,\s*cur\.s\.persistence\) && !sending && !panelOpen && !activeBlocker\}/,
    'AgentsChat rewindIdle must gate on !sending && !panelOpen && !activeBlocker',
  )
}

// 5. DraftCard direct clear + Clear & Send flow (no redundant Confirm popup)
{
  const draftCardSrc = readSrc('../src/terminal/DraftCard.tsx')
  assert.equal(draftCardSrc.includes('<Confirm'), false, 'DraftCard must not render redundant <Confirm> dialog')

  i18n.setLang('zh-CN')
  const withComposerHtml = renderToStaticMarkup(
    React.createElement(DraftCard, {
      draft: '/mo',
      busy: '',
      hasComposerText: true,
      onClearAndSend: () => {},
      onSend: () => {},
      onClear: () => {},
      onTerminal: () => {},
      onClose: () => {},
    }),
  )
  assert.match(withComposerHtml, /终端输入框留有未发文字/)
  assert.match(withComposerHtml, /btn-primary[^>]*>清空残留并发送当前消息</, 'Clear & Send must be primary button when composer has text')
  assert.match(withComposerHtml, /btn-ghost[^>]*>发送终端里这段文字</)
  assert.match(withComposerHtml, /btn-ghost[^>]*>仅清空终端残留</)

  const busyClearSendHtml = renderToStaticMarkup(
    React.createElement(DraftCard, {
      draft: '/mo',
      busy: 'clear_and_send',
      hasComposerText: true,
      onClearAndSend: () => {},
      onSend: () => {},
      onClear: () => {},
      onTerminal: () => {},
      onClose: () => {},
    }),
  )
  assert.match(busyClearSendHtml, /正在清空并发送…/)

  const emptyComposerHtml = renderToStaticMarkup(
    React.createElement(DraftCard, {
      draft: '/mo',
      busy: '',
      hasComposerText: false,
      onClearAndSend: () => {},
      onSend: () => {},
      onClear: () => {},
      onTerminal: () => {},
      onClose: () => {},
    }),
  )
  assert.doesNotMatch(emptyComposerHtml, /清空残留并发送当前消息/, 'Clear & Send must be hidden when composer is empty')
  assert.match(emptyComposerHtml, /btn-primary[^>]*>发送终端里这段文字</, 'Send terminal text must be primary when composer is empty')
  assert.match(emptyComposerHtml, /btn-ghost[^>]*>仅清空终端残留</)

  i18n.setLang('en')
  const withComposerEn = renderToStaticMarkup(
    React.createElement(DraftCard, {
      draft: '/mo',
      busy: '',
      hasComposerText: true,
      onClearAndSend: () => {},
      onSend: () => {},
      onClear: () => {},
      onTerminal: () => {},
      onClose: () => {},
    }),
  )
  assert.match(withComposerEn, /Leftover text in terminal input/)
  assert.match(withComposerEn, /Clear leftover &amp; send my message/)
  assert.match(withComposerEn, /Send terminal text/)
  assert.match(withComposerEn, /Clear terminal text only/)
}

// 6. Real headless Chromium E2E test (P0-1 & P1-3):
//    (a) 409 box_draft opens DraftCard keeping composer text -> clicking
//        "Clear leftover & send my message" calls POST /conversation/box-draft
//        (action: 'clear') and immediately fires POST /conversation/send (200 OK),
//        emptying composer and closing DraftCard (no stale blocked closure!).
//    (b) Switching panes while POST /conversation/box-draft (clear) is in-flight
//        MUST NOT fire POST /conversation/send into the newly focused pane!
function findChromium() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean)
  const pwCache = join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    try {
      for (const entry of readdirSync(pwCache).sort().reverse()) {
        if (entry.startsWith('chromium_headless_shell-')) {
          candidates.push(join(pwCache, entry, 'chrome-headless-shell-linux64', 'chrome-headless-shell'))
        } else if (entry.startsWith('chromium-')) {
          candidates.push(join(pwCache, entry, 'chrome-linux64', 'chrome'))
        }
      }
    } catch {
      // ignore
    }
  }
  return candidates.find((p) => existsSync(p))
}

async function runDraftCardClearAndSendE2E() {
  const bin = findChromium()
  assert.ok(bin, 'headless Chromium binary required for DraftCard Clear & Send E2E test')

  const here = dirname(fileURLToPath(import.meta.url))
  const webDir = resolve(here, '..')
  const cacheBase = join(webDir, 'node_modules', '.cache', 'agy-draftcard-e2e')
  mkdirSync(cacheBase, { recursive: true })
  const buildOutDir = await appDist()
  const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const STATIC_MIME = {
    '.html': 'text/html; charset=utf-8',
    '.js': 'text/javascript; charset=utf-8',
    '.mjs': 'text/javascript; charset=utf-8',
    '.css': 'text/css; charset=utf-8',
    '.json': 'application/json; charset=utf-8',
    '.svg': 'image/svg+xml',
    '.png': 'image/png',
    '.woff': 'font/woff',
    '.woff2': 'font/woff2',
    '.webmanifest': 'application/manifest+json; charset=utf-8',
  }

  const nowSec = Math.floor(Date.now() / 1000)
  const sessId = '1111222233334444'
  const sendCalls = []
  const boxDraftCalls = []
  let failSendWithDraft = true
  let holdBoxDraft = false
  let releaseBoxDraft = null
  let boxDraftArrived = null

  const readBody = (req) =>
    new Promise((resolveBody) => {
      const chunks = []
      req.on('data', (c) => chunks.push(c))
      req.on('end', () => resolveBody(Buffer.concat(chunks).toString('utf8')))
    })

  const sendJson = (res, obj, status = 200) => {
    res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store', Connection: 'close' })
    res.end(JSON.stringify(obj))
  }

  let appServer = null
  let proc = null
  let ws = null
  try {
    const resolvedDist = resolve(buildOutDir)
    const indexHtml = readFileSync(join(resolvedDist, 'index.html'))
    appServer = http.createServer((req, res) => {
      const url = new URL(req.url || '/', 'http://127.0.0.1')
      const p = url.pathname
      if (p.startsWith('/api/')) {
        if (p === '/api/bootstrap') {
          return sendJson(res, {
            version: 'v0.2.0-test',
            commit: 'test',
            setup_needed: false,
            exited_agents: false,
            user: { id: 1, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true, totp: false, must_change_password: false, mfa_required: false },
            recordings: false,
            local_login: 'all',
            default_language: 'en',
          })
        }
        if (p === '/api/me') {
          return sendJson(res, { id: 1, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true, totp: false, must_change_password: false, mfa_required: false })
        }
        if (p === '/api/prefs') return sendJson(res, {})
        if (p === '/api/hosts') {
          return sendJson(res, [{ id: 1, name: 'dev-host', address: '127.0.0.1', port: 22, username: 'alice', auth: 'key', host_key_trusted: true }])
        }
        if (p === '/api/sessions') {
          return sendJson(res, [
            {
              id: sessId,
              host_id: 1,
              host_name: 'dev-host',
              state: 'running',
              persistence: 'herdr',
              mux_session: 'default',
              created_at: nowSec - 600,
              viewers: 1,
              cols: 120,
              rows: 40,
              title: 'default',
              meta: {
                t: 'herdr',
                session: 'default',
                version: '0.9.5',
                waiting: 0,
                workspaces: [
                  {
                    id: 'w1',
                    label: 'main-ws',
                    number: 1,
                    agents: [
                      {
                        pane_id: 'w1:p1',
                        agent: 'agy',
                        status: 'idle',
                        title: 'Agy Pane One',
                        cwd: '/repo/one',
                        session: '11111111-1111-4111-8111-111111111111',
                        terminal_id: 'term-p1',
                        since: (nowSec - 100) * 1000,
                        round: 1,
                      },
                      {
                        pane_id: 'w1:p2',
                        agent: 'agy',
                        status: 'idle',
                        title: 'Agy Pane Two',
                        cwd: '/repo/two',
                        session: '22222222-2222-4222-8222-222222222222',
                        terminal_id: 'term-p2',
                        since: (nowSec - 50) * 1000,
                        round: 1,
                      },
                    ],
                  },
                ],
              },
            },
          ])
        }
        if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
        if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
        if (p === '/api/translate/config') return sendJson(res, { enabled: false, mode: 'translate', source: 'system', has_system_default: false })
        if (p === '/api/speech/config') return sendJson(res, { enabled: false, source: 'system', has_system_default: false })
        if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
        if (p === '/api/corrald/notices') return sendJson(res, { notices: [], scope_changes: [] })
        if (p === `/api/sessions/${sessId}/conversation` && req.method === 'GET') {
          const pane = url.searchParams.get('pane') || 'w1:p1'
          const isP2 = pane === 'w1:p2'
          return sendJson(res, {
            available: true,
            bind: {
              agent: 'agy',
              session: isP2 ? '22222222-2222-4222-8222-222222222222' : '11111111-1111-4111-8111-111111111111',
              cwd: isP2 ? '/repo/two' : '/repo/one',
              pid: isP2 ? 4200 : 4100,
              start: 100,
              pane,
              title: isP2 ? 'Agy Pane Two' : 'Agy Pane One',
            },
            entries: [
              { id: `u-${pane}`, seq: 1, role: 'user', ts: '2026-12-20T03:00:00Z', parts: [{ kind: 'text', text: `Prompt in ${pane}` }] },
              { id: `a-${pane}`, seq: 2, role: 'assistant', ts: '2026-12-20T03:00:05Z', parts: [{ kind: 'text', text: `Reply in ${pane}` }] },
            ],
            gen: 1,
            rev: 1,
            older: false,
          })
        }
        if (p === `/api/sessions/${sessId}/conversation/send` && req.method === 'POST') {
          void readBody(req).then((raw) => {
            const body = JSON.parse(raw || '{}')
            sendCalls.push(body)
            if (failSendWithDraft && body.pane === 'w1:p1') {
              failSendWithDraft = false
              return sendJson(
                res,
                {
                  error: 'draft',
                  message: 'its input holds words typed in the terminal',
                  extra: {
                    draft: '/mo',
                    digest: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
                  },
                },
                409,
              )
            }
            return sendJson(res, { ok: true })
          })
          return
        }
        if (p === `/api/sessions/${sessId}/conversation/box-draft` && req.method === 'POST') {
          void readBody(req).then((raw) => {
            const body = JSON.parse(raw || '{}')
            boxDraftCalls.push(body)
            if (holdBoxDraft) {
              holdBoxDraft = false
              if (boxDraftArrived) boxDraftArrived()
              releaseBoxDraft = () => sendJson(res, { ok: true })
              return
            }
            return sendJson(res, { ok: true })
          })
          return
        }
        return sendJson(res, {})
      }
      const rel = p === '/' ? 'index.html' : decodeURIComponent(p).replace(/^\/+/, '')
      const abs = resolve(resolvedDist, rel)
      if (abs.startsWith(resolvedDist + '/') && existsSync(abs) && statSync(abs).isFile()) {
        res.writeHead(200, { 'Content-Type': STATIC_MIME[extname(abs).toLowerCase()] || 'application/octet-stream' })
        res.end(readFileSync(abs))
        return
      }
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(indexHtml)
    })
    await new Promise((r) => appServer.listen(0, '127.0.0.1', r))
    const baseUrl = `http://127.0.0.1:${appServer.address().port}`

    proc = spawn(
      bin,
      ['--headless', '--disable-gpu', '--no-sandbox', `--user-data-dir=${chromeUserDataDir}`, ...testBrowserFlags, '--remote-debugging-port=0', 'about:blank'],
      { stdio: ['ignore', 'pipe', 'pipe'], detached: true },
    )
    let stderr = ''
    const wsUrl = await new Promise((resolveWs, rejectWs) => {
      const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timeout: ${stderr}`)), 60000)
      proc.stderr.on('data', (d) => {
        stderr = (stderr + d.toString()).slice(-4096)
        const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderr)
        if (m) {
          clearTimeout(timer)
          resolveWs(m[1])
        }
      })
      proc.on('exit', (code, sig) => {
        clearTimeout(timer)
        rejectWs(new Error(`Chromium exited early (${code}/${sig}): ${stderr}`))
      })
    })
    const cdpPort = new URL(wsUrl).port
    const target = await waitPageTarget(cdpPort)
    ws = new WebSocket(target.webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      ws.addEventListener('open', res, { once: true })
      ws.addEventListener('error', (e) => rej(new Error(`CDP open error: ${e?.message}`)), { once: true })
    })

    let msgId = 0
    const pending = new Map()
    ws.addEventListener('message', (ev) => {
      const data = JSON.parse(String(ev.data))
      if (data.id && pending.has(data.id)) {
        const { res, rej } = pending.get(data.id)
        pending.delete(data.id)
        if (data.error) rej(new Error(`CDP ${data.error.code}: ${data.error.message}`))
        else res(data.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = ++msgId
        pending.set(id, { res, rej })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJS = async (expression) => {
      const r = await cdp('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })
      if (r.exceptionDetails) {
        throw new Error(`JS error: ${r.exceptionDetails.exception?.description || r.exceptionDetails.text}`)
      }
      return r.result?.value
    }
    const waitFor = async (label, fn, timeoutMs = 15000) => {
      const start = Date.now()
      while (Date.now() - start < timeoutMs) {
        const v = await fn()
        if (v) return v
        await new Promise((r) => setTimeout(r, 60))
      }
      const diag = await evalJS(`JSON.stringify({ href: location.href, text: (document.body?.innerText || '').slice(0, 500) })`).catch(() => '')
      throw new Error(`Timed out waiting for: ${label} (${diag})`)
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')
    await cdp('Emulation.setFocusEmulationEnabled', { enabled: true })
    await cdp('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false })
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=${sessId}&pane=w1%3Ap1` })

    // Wait for Agy Pane One conversation to load and composer textarea to be ready.
    await waitFor('Agy Pane One loaded', () =>
      evalJS(`document.body.innerText.includes('Reply in w1:p1') && !!document.querySelector('textarea')`),
    )

    // Case A: Trigger 409 draft on send -> DraftCard opens -> click "Clear leftover & send my message"
    // -> assert box-draft (clear) immediately followed by send (200 OK), composer empties & DraftCard closes.
    await evalJS(`(() => {
      const ta = document.querySelector('textarea')
      const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set
      set.call(ta, 'Hello after clear')
      ta.dispatchEvent(new Event('input', { bubbles: true }))
    })()`)
    await waitFor('send button enabled', () =>
      evalJS(`(() => {
        const btns = [...document.querySelectorAll('button')]
        const sendBtn = btns.find((b) => !b.disabled && /send|发送/i.test(b.getAttribute('aria-label') || b.title || b.textContent || ''))
        if (!sendBtn) return false
        sendBtn.click()
        return true
      })()`),
    )

    await waitFor('DraftCard visible with Clear & Send button', () =>
      evalJS(`(() => {
        const card = document.querySelector('.convo-draft-card')
        if (!card) return false
        const btn = [...card.querySelectorAll('button')].find((b) => /Clear leftover & send my message|清空残留并发送当前消息/.test(b.textContent || ''))
        const ta = document.querySelector('textarea')
        return Boolean(btn && ta && ta.value === 'Hello after clear')
      })()`),
    )

    await evalJS(`(() => {
      const card = document.querySelector('.convo-draft-card')
      const btn = [...card.querySelectorAll('button')].find((b) => /Clear leftover & send my message|清空残留并发送当前消息/.test(b.textContent || ''))
      btn.click()
    })()`)

    await waitFor('box-draft clear followed by 2nd send', () => boxDraftCalls.length === 1 && sendCalls.length === 2)
    assert.equal(boxDraftCalls[0].action, 'clear', 'first box-draft call must be action=clear')
    assert.equal(boxDraftCalls[0].pane, 'w1:p1')
    assert.equal(sendCalls[1].pane, 'w1:p1', 'second send must target w1:p1')
    assert.equal(sendCalls[1].text, 'Hello after clear', 'second send must carry user composer text')
    await waitFor('DraftCard closed and composer emptied', () =>
      evalJS(`!document.querySelector('.convo-draft-card') && (document.querySelector('textarea')?.value || '') === ''`),
    )

    // Case B: Switch pane to w1:p2 while POST /conversation/box-draft (clear) is in-flight ->
    // releasing box-draft MUST NOT fire POST /conversation/send into w1:p2!
    failSendWithDraft = true
    holdBoxDraft = true
    const arrivedPromise = new Promise((r) => {
      boxDraftArrived = r
    })

    await evalJS(`(() => {
      const ta = document.querySelector('textarea')
      const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set
      set.call(ta, 'Do not leak to pane 2')
      ta.dispatchEvent(new Event('input', { bubbles: true }))
    })()`)
    await waitFor('send button clicked for Case B', () =>
      evalJS(`(() => {
        const btns = [...document.querySelectorAll('button')]
        const sendBtn = btns.find((b) => !b.disabled && /send|发送/i.test(b.getAttribute('aria-label') || b.title || b.textContent || ''))
        if (!sendBtn) return false
        sendBtn.click()
        return true
      })()`),
    )
    await waitFor('DraftCard reopened for Case B', () =>
      evalJS(`Boolean(document.querySelector('.convo-draft-card'))`),
    )
    const sendCountBeforeCaseBClear = sendCalls.length
    await evalJS(`(() => {
      const card = document.querySelector('.convo-draft-card')
      const btn = [...card.querySelectorAll('button')].find((b) => /Clear leftover & send my message|清空残留并发送当前消息/.test(b.textContent || ''))
      btn.click()
    })()`)
    await arrivedPromise

    // Switch sidebar selection to Agy Pane Two while box-draft is still in flight.
    await evalJS(`(() => {
      const row = [...document.querySelectorAll('button, [role="button"], li, a')].find((el) => /Agy Pane Two/.test(el.textContent || ''))
      if (!row) throw new Error('Agy Pane Two row not found')
      row.click()
    })()`)
    await waitFor('Agy Pane Two loaded', () => evalJS(`document.body.innerText.includes('Reply in w1:p2')`))

    // Release the held box-draft response from w1:p1 and wait briefly to ensure no stray send fires.
    releaseBoxDraft()
    await new Promise((r) => setTimeout(r, 400))
    assert.equal(
      sendCalls.length,
      sendCountBeforeCaseBClear,
      `switching pane while box-draft clear is in flight must NOT fire send into w1:p2 (got ${JSON.stringify(sendCalls.slice(sendCountBeforeCaseBClear))})`,
    )
  } finally {
    try {
      ws?.close()
    } catch {
      // ignore
    }
    if (proc?.pid) {
      try {
        process.kill(-proc.pid, 'SIGKILL')
      } catch {
        try {
          proc.kill('SIGKILL')
        } catch {
          // ignore
        }
      }
    }
    if (appServer) {
      await new Promise((r) => appServer.close(r))
    }
    rmSync(chromeUserDataDir, { recursive: true, force: true })
  }
}

await runDraftCardClearAndSendE2E()

console.log('test-agy-wave3: all assertions passed')
