import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const loadTS = async (rel, patch = (s) => s) => {
  const src = patch(readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8'))
  const js = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  return import(`data:text/javascript;base64,${Buffer.from(js).toString('base64')}`)
}

const askData = JSON.parse(readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8'))
const screenDecorJs = ts.transpileModule(
  readFileSync(fileURLToPath(new URL('../src/terminal/screenDecor.ts', import.meta.url)), 'utf8'),
  { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
).outputText
const screenDecorUrl = `data:text/javascript;base64,${Buffer.from(screenDecorJs).toString('base64')}`
const { choices, codexAsk, footerSupportsDigitKeys, promptBlock, question } = await loadTS('../src/terminal/menu.ts', (s) =>
  s.replace("'./screenDecor'", `'${screenDecorUrl}'`),
)
const { choiceText, lasting, questionText } = await loadTS('../src/terminal/askText.ts', (s) =>
  s
    .replace("import { getLang, t } from '../i18n'", "const getLang = () => 'zh-CN'; const t = (k) => k;")
    .replace("import askTextData from './askTextData.json'", `const askTextData = ${JSON.stringify(askData)};`),
)
const { remeasureTerminalOnFontLoad } = await loadTS('../src/terminal/termFont.ts')

const fixture = (name) =>
  readFileSync(fileURLToPath(new URL(`../../internal/web/testdata/trust-screens/${name}`, import.meta.url)), 'utf8')

// 1. Codex 0.172 trust prompt -> Chinese option card (no askUnread fallback) AND
//    arrow+enter navigation keys (footer "enter continue · esc back" has NO digit hint!).
const codexScreen = fixture('codex-0.172-trust.txt')
const codexOpts = choices(codexScreen, 'codex')
assert.deepEqual(
  codexOpts.map((o) => ({ key: o.key, label: o.label, keys: o.keys })),
  [
    { key: '1', label: 'Trust and continue', keys: ['enter'] },
    { key: '2', label: 'Back to Agent Command Center', keys: ['down', 'enter'] },
  ],
)
const codexAfterScreen = fixture('codex-0.172-trust-after.txt')
const codexAfterOpts = choices(codexAfterScreen, 'codex')
assert.deepEqual(
  codexAfterOpts.map((o) => ({ key: o.key, label: o.label, keys: o.keys })),
  [
    { key: '1', label: 'Trust and continue', keys: ['enter'] },
    { key: '2', label: 'Back to Agent Command Center', keys: ['down', 'enter'] },
  ],
)
const cx = codexAsk(codexScreen)
assert.ok(cx && cx.kind === 'trust', 'Codex 0.172 trust prompt must be parsed by codexAsk')
assert.equal(questionText(cx.question), '你信任这个文件夹吗？')
assert.deepEqual(cx.lines, ['/home/user/projects/demo'])
assert.equal(cx.reason, 'Codex can read, edit, and run files here.')
assert.equal(choiceText(codexOpts[0].label).text, '信任此文件夹并继续')
assert.equal(choiceText(codexOpts[1].label).text, '返回智能体控制中心')

// 2. Antigravity trust prompt -> Chinese option card (promptBlock present, no PanelWindow fallback).
const agyScreen = fixture('agy-trust.txt')
const agyOpts = choices(agyScreen, 'agy')
assert.deepEqual(
  agyOpts.map((o) => ({ key: o.key, label: o.label, keys: o.keys })),
  [
    { key: '1', label: 'Yes, I trust this folder', keys: ['enter'] },
    { key: '2', label: 'No, exit', keys: ['down', 'enter'] },
  ],
)
assert.equal(question(agyScreen), 'Do you trust the contents of this project?')
assert.equal(questionText(question(agyScreen)), '你信任这个项目的内容吗？')
const agyBlock = promptBlock(agyScreen)
assert.ok(agyBlock, 'Antigravity trust prompt must produce a promptBlock so ReplyDialog renders a card instead of PanelWindow')
assert.equal(agyBlock.head, 'Accessing workspace')
assert.deepEqual(agyBlock.lines, ['/home/user/projects/demo'])
assert.equal(agyBlock.reason, 'Antigravity CLI requires permission to read, edit, and execute files here.')
assert.equal(choiceText(agyOpts[0].label).text, '是的，信任此文件夹')
assert.equal(choiceText(agyOpts[1].label).text, '不信任，退出')

// 3. Embedded terminal font-load re-measurement and spacing rules.
let remeasured = 0
let clearedAtlas = 0
let refreshed = 0
const fakeTerm = {
  rows: 24,
  options: { fontFamily: "'JetBrains Mono', monospace" },
  clearTextureAtlas() {
    clearedAtlas++
  },
  refresh() {
    refreshed++
  },
}
const listeners = new Set()
globalThis.document = {
  fonts: {
    load: async () => [],
    ready: Promise.resolve(),
    addEventListener: (_ev, fn) => listeners.add(fn),
    removeEventListener: (_ev, fn) => listeners.delete(fn),
  },
}
const stop = remeasureTerminalOnFontLoad(fakeTerm, "'JetBrains Mono', monospace", 13, () => true, () => {
  remeasured++
})
await new Promise((r) => setTimeout(r, 10))
assert.ok(remeasured >= 1, 'must remeasure after JetBrains Mono finishes loading')
assert.ok(clearedAtlas >= 1, 'must clear texture atlas on font load')
assert.ok(refreshed >= 1, 'must refresh terminal rows on font load')
assert.equal(fakeTerm.options.fontFamily, "'JetBrains Mono', monospace, monospace")
stop()
assert.equal(listeners.size, 0, 'cleanup must detach loadingdone listener')

const paneSrc = readFileSync(fileURLToPath(new URL('../src/terminal/PaneTerminal.tsx', import.meta.url)), 'utf8')
const recSrc = readFileSync(fileURLToPath(new URL('../src/pages/Recordings.tsx', import.meta.url)), 'utf8')
const termCSS = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
const appCSS = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
assert.match(paneSrc, /remeasureTerminalOnFontLoad\(/, 'PaneTerminal must remeasure after font load')
assert.match(recSrc, /remeasureTerminalOnFontLoad\(/, 'Recordings terminal must remeasure after font load')
assert.match(termCSS, /\.xterm\s*\{[^}]*font-variant-ligatures:\s*none;[^}]*font-kerning:\s*none;[^}]*letter-spacing:\s*0;/, '.xterm must disable ligatures/kerning and reset letter-spacing')
assert.match(termCSS, /\.convo-panelwin-screen\s*\{[^}]*font-variant-ligatures:\s*none;[^}]*font-kerning:\s*none;[^}]*letter-spacing:\s*0;/, '.convo-panelwin-screen must disable ligatures/kerning and reset letter-spacing')
assert.match(appCSS, /\.reply-screen\s*\{[^}]*font-variant-ligatures:\s*none;[^}]*font-kerning:\s*none;[^}]*letter-spacing:\s*0;/, '.reply-screen must disable ligatures/kerning and reset letter-spacing')

// 4. Codex 0.172 startup update dialog -> Chinese option card with local-install warning
//    and arrow+enter keys (footer "enter continue · esc skip" has NO digit hint).
const codexUpScreen = fixture('codex-0.172-update.txt')
const codexUpOpts = choices(codexUpScreen, 'codex')
assert.deepEqual(
  codexUpOpts.map((o) => ({ key: o.key, label: o.label, keys: o.keys })),
  [
    { key: '1', label: 'Update now (runs `npm install -g @openai/codex`)', keys: ['enter'] },
    { key: '2', label: 'Skip', keys: ['down', 'enter'] },
    { key: '3', label: 'Skip until next version', keys: ['down', 'down', 'enter'] },
  ],
)
const cxUp = codexAsk(codexUpScreen)
assert.ok(cxUp && cxUp.kind === 'update', 'Codex 0.172 update dialog must be parsed by codexAsk')
assert.equal(questionText(cxUp.question), '有新版本可更新（0.172.0 → 0.173.0）')
assert.equal(choiceText(codexUpOpts[0].label).text, '立即更新（会运行 npm install -g @openai/codex）')
assert.equal(choiceText(codexUpOpts[1].label).text, '跳过')
assert.equal(choiceText(codexUpOpts[2].label).text, '这个版本不再提示')
assert.equal(lasting(codexUpOpts[0].label), 'install', 'Update now must flag local install modification and require confirm')
assert.equal(lasting(codexUpOpts[1].label), undefined)
assert.equal(lasting(codexUpOpts[2].label), undefined)

// 5. Claude Code 2.1.334 Bash approval (with auto-mode tip & new options).
const claudeAppScreen = fixture('claude-approval-2.1.334.txt')
const claudeAppOpts = choices(claudeAppScreen, 'claude')
assert.equal(claudeAppOpts.length, 4)
assert.deepEqual(
  claudeAppOpts.map((o) => o.keys),
  [['enter'], ['down', 'enter'], ['down', 'down', 'enter'], ['down', 'down', 'down', 'enter']],
)
assert.equal(choiceText(claudeAppOpts[0].label).text, '允许这一次')
assert.equal(choiceText(claudeAppOpts[1].label).text, '允许，以后在这个项目里访问 /work/proj 不再问')
assert.equal(choiceText(claudeAppOpts[2].label).text, '允许，并切到自动模式')
assert.equal(choiceText(claudeAppOpts[3].label).text, '拒绝')
const claudeAppBlock = promptBlock(claudeAppScreen)
assert.ok(claudeAppBlock && claudeAppBlock.head === 'Bash command', 'Claude 2.1.334 approval must parse promptBlock')
assert.equal(question(claudeAppScreen), 'Do you want to proceed?')

// 5b. Hint-driven digit vs arrow+enter selection: only footers explicitly
//     advertising digit-key option selection omit keys (send digit keys).
assert.equal(footerSupportsDigitKeys('enter continue · esc back'), false)
assert.equal(footerSupportsDigitKeys('↑/↓ Navigate · enter Confirm'), false)
assert.equal(footerSupportsDigitKeys('↑↓ select · ←→ 1-4 scope · e edit · ↵ confirm · esc cancel'), false)
assert.equal(footerSupportsDigitKeys('1-3 to select · esc cancel'), true)
const digitMenu = ['Choose one?', '❯ 1. Alpha', '  2. Beta', '1-2 to select · esc cancel'].join('\n')
assert.deepEqual(
  choices(digitMenu, 'claude').map((o) => ({ key: o.key, keys: o.keys })),
  [
    { key: '1', keys: undefined },
    { key: '2', keys: undefined },
  ],
)

// 5c. Antigravity trust prompt with trailing border/status line still parses as cursorMenu.
const agyBoxed = agyScreen.trimEnd() + '\n╰──────────────────────────────────────╯\n'
assert.deepEqual(
  choices(agyBoxed, 'agy').map((o) => ({ key: o.key, label: o.label, keys: o.keys })),
  [
    { key: '1', label: 'Yes, I trust this folder', keys: ['enter'] },
    { key: '2', label: 'No, exit', keys: ['down', 'enter'] },
  ],
)

// 6. Approval card amend input height & bottom button clipping guards (CSS).
assert.match(termCSS, /\.convo-ask-amend \.input\s*\{[^}]*flex:\s*none;[^}]*min-height:\s*36px;/, 'amend input must override flex:1 in column layout so it is not squashed to 23px')
assert.match(termCSS, /@media \(pointer: coarse\)\s*\{\s*\.convo-ask-amend \.input\s*\{\s*min-height:\s*44px;/, 'amend input must be 44px tall on touch devices')
assert.match(termCSS, /\.convo-dock-ask > \*\s*\{\s*flex:\s*none;\s*\}/, 'dock ask card must not shrink and clip its bottom action row')

// 7. Review #7: NewAgentDialog only resets idempotency key when closed === true,
//    and advises refreshing to check when closed is absent/uncertain.
const newAgentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
assert.match(newAgentSrc, /if \(err\.extra\.closed === true\) keyFor\.sig = ''/, 'must only reset idempotency key when closed === true')
assert.doesNotMatch(newAgentSrc, /err\.extra\.closed !== false\) keyFor\.sig = ''/, 'must not reset idempotency key when closed is absent')
assert.match(newAgentSrc, /newAgent\.checkStarted/, 'must prompt user to refresh/check when closed is absent')

console.log('trust cards & embedded terminal spacing tests: ok')

// A subagent's permission prompt (Claude Code 2.1.334): "· from the <type> agent" after the head.
const subScreen = "\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\n Bash command \u00b7 from the general-purpose agent\n Tip: auto mode handles these prompts for you \u2014 choose \"switch to auto mode\" below\n Sub marker\n\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\n touch /home/alice/ccprobe/sub-approved\n\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\u254c\n Do you want to proceed?\n \u276f 1. Yes\n   2. Yes, and always allow access to /home/alice/ccprobe from this project\n   3. Yes, and switch to auto mode \u00b7 auto mode handles these prompts for you\n   4. No\n\n Esc to cancel \u00b7 Tab to amend \u00b7 ctrl+x ctrl+k twice to stop background agents"
const subBlock = promptBlock(subScreen)
assert.ok(subBlock, 'a subagent permission prompt must give a promptBlock (not the screen fallback)')
assert.equal(subBlock.head, 'Bash command')
assert.equal(subBlock.agent, 'general-purpose')
assert.ok(subBlock.lines.some((l) => l.includes('touch /home/alice/ccprobe/sub-approved')))
assert.ok(!subBlock.lines.some((l) => /^\s*Tip:/.test(l)))
const notHead = promptBlock(subScreen.replace('Bash command · from the general-purpose agent', 'rm -rf x · from the general-purpose agent'))
assert.equal(notHead, null, 'a suffix after anything but a known head is not a head')
console.log('subagent prompt head: ok')
