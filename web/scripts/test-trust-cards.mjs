import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const loadTS = async (rel, patch = (s) => s) => {
  const src = patch(readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8'))
  const js = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  return import(`data:text/javascript;base64,${Buffer.from(js).toString('base64')}`)
}

const askData = JSON.parse(readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8'))
const { choices, codexAsk, promptBlock, question } = await loadTS('../src/terminal/menu.ts')
const { choiceText, lasting, questionText } = await loadTS('../src/terminal/askText.ts', (s) =>
  s
    .replace("import { getLang, t } from '../i18n'", "const getLang = () => 'zh-CN'; const t = (k) => k;")
    .replace("import askTextData from './askTextData.json'", `const askTextData = ${JSON.stringify(askData)};`),
)
const { remeasureTerminalOnFontLoad } = await loadTS('../src/terminal/termFont.ts')

const fixture = (name) =>
  readFileSync(fileURLToPath(new URL(`../../internal/web/testdata/trust-screens/${name}`, import.meta.url)), 'utf8')

// 1. Codex 0.172 trust prompt -> Chinese option card (no askUnread fallback).
const codexScreen = fixture('codex-0.172-trust.txt')
const codexOpts = choices(codexScreen, 'codex')
assert.deepEqual(
  codexOpts.map((o) => ({ key: o.key, label: o.label })),
  [
    { key: '1', label: 'Trust and continue' },
    { key: '2', label: 'Back to Agent Command Center' },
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

// 4. Codex 0.172 startup update dialog -> Chinese option card with local-install warning.
const codexUpScreen = fixture('codex-0.172-update.txt')
const codexUpOpts = choices(codexUpScreen, 'codex')
assert.deepEqual(
  codexUpOpts.map((o) => ({ key: o.key, label: o.label })),
  [
    { key: '1', label: 'Update now (runs `npm install -g @openai/codex`)' },
    { key: '2', label: 'Skip' },
    { key: '3', label: 'Skip until next version' },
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
assert.equal(choiceText(claudeAppOpts[0].label).text, '允许这一次')
assert.equal(choiceText(claudeAppOpts[1].label).text, '允许，以后在这个项目里访问 /work/proj 不再问')
assert.equal(choiceText(claudeAppOpts[2].label).text, '允许，并切到自动模式')
assert.equal(choiceText(claudeAppOpts[3].label).text, '拒绝')
const claudeAppBlock = promptBlock(claudeAppScreen)
assert.ok(claudeAppBlock && claudeAppBlock.head === 'Bash command', 'Claude 2.1.334 approval must parse promptBlock')
assert.equal(question(claudeAppScreen), 'Do you want to proceed?')

// 6. Approval card amend input height & bottom button clipping guards (CSS).
assert.match(termCSS, /\.convo-ask-amend \.input\s*\{[^}]*flex:\s*none;[^}]*min-height:\s*36px;/, 'amend input must override flex:1 in column layout so it is not squashed to 23px')
assert.match(termCSS, /@media \(pointer: coarse\)\s*\{\s*\.convo-ask-amend \.input\s*\{\s*min-height:\s*44px;/, 'amend input must be 44px tall on touch devices')
assert.match(termCSS, /\.convo-dock-ask > \*\s*\{\s*flex:\s*none;\s*\}/, 'dock ask card must not shrink and clip its bottom action row')

console.log('trust cards & embedded terminal spacing tests: ok')
