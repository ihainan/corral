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
const { asksQuestion, choices, codexAsk, escActionOf, footerSupportsDigitKeys, isNonToolStartupMenu, promptBlock, question, terminalOnlyStartupReason } = await loadTS('../src/terminal/menu.ts', (s) =>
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

// 7. Review #7 / Review3 #1: NewAgentDialog only resets idempotency key on
//    start_failed when closed is explicitly boolean (confirmed not started),
//    and advises refreshing to check when closed is absent/uncertain.
const newAgentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
assert.match(newAgentSrc, /if \(typeof err\.extra\.closed === 'boolean'\) keyFor\.sig = ''/, 'must only reset idempotency key on start_failed when closed is explicitly boolean')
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

// 8. Claude Code 2.1.346 trust prompt (structural detection, wording-independent,
//    verified down+enter navigation from default "No, exit", clean card, no free-text input).
const claude21346 = fixture('claude-2.1.346-trust.txt')
const claude21346Opts = choices(claude21346, 'claude')
assert.deepEqual(
  claude21346Opts.map((o) => ({ key: o.key, label: o.label, keys: o.keys })),
  [
    { key: '1', label: 'No, exit', keys: ['enter'] },
    { key: '2', label: 'Yes, I trust this folder', keys: ['down', 'enter'] },
  ],
)
assert.equal(question(claude21346), 'Trust this folder?')
assert.equal(questionText(question(claude21346)), '你信任这个文件夹吗？')
const claude21346Block = promptBlock(claude21346)
assert.ok(claude21346Block && claude21346Block.nonToolKind === 'trust', 'Claude 2.1.346 trust prompt must produce a structured trust promptBlock')
assert.deepEqual(claude21346Block.lines, ['/home/user/proj'])
assert.equal(claude21346Block.reason, "Claude Code'll be able to read, edit, and execute files here.")
assert.equal(isNonToolStartupMenu(claude21346, 'claude'), true)
assert.equal(escActionOf(claude21346), 'cancel')
// Structural wording independence: replacing the safety-check sentence still parses cleanly.
const claudeAltWording = claude21346.replace(
  "Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source project, or work from\n your team). If not, take a moment to review what's in this folder first.",
  'Workspace check: confirm you want to open this directory.',
)
assert.equal(questionText(question(claudeAltWording)), '你信任这个文件夹吗？')
assert.equal(isNonToolStartupMenu(claudeAltWording, 'claude'), true)

// 9. Codex 0.177.3 trust prompt (multi-line wrapped question + "^c quit" footer,
//    complete body without dropping first sentence, Chinese options, Esc = "back").
const codex0177 = fixture('codex-0.177-trust.txt')
const codex0177Opts = choices(codex0177, 'codex')
assert.deepEqual(
  codex0177Opts.map((o) => ({ key: o.key, label: o.label, keys: o.keys })),
  [
    { key: '1', label: 'Trust and continue', keys: ['enter'] },
    { key: '2', label: 'Back to Agent Command Center', keys: ['down', 'enter'] },
  ],
)
const cx177 = codexAsk(codex0177)
assert.ok(cx177 && cx177.kind === 'trust', 'Codex 0.177.3 trust prompt must parse via codexAsk')
assert.equal(questionText(cx177.question), '你信任这个文件夹吗？')
assert.deepEqual(cx177.lines, ['/home/user/proj'])
assert.ok(
  cx177.reason?.startsWith('Codex can read, edit, and run files here, subject to your permission settings.'),
  'Codex 0.177.3 body must start at the beginning of the sentence, never mid-sentence',
)
assert.ok(cx177.reason?.includes('Your trust decision will be saved.'))
assert.equal(choiceText(codex0177Opts[0].label).text, '信任此文件夹并继续')
assert.equal(choiceText(codex0177Opts[1].label).text, '返回智能体控制中心')
assert.equal(escActionOf(codex0177), 'back')
assert.equal(isNonToolStartupMenu(codex0177, 'codex'), true)

// 10. Antigravity trust prompt variants: no-blank, narrow wrapped, and boxed -> title is ALWAYS the question itself.
const agyNoBlank = fixture('agy-trust-noblank.txt')
assert.equal(questionText(question(agyNoBlank)), '你信任这个项目的内容吗？')
assert.equal(escActionOf(agyNoBlank), 'none')
assert.equal(isNonToolStartupMenu(agyNoBlank, 'agy'), true)

const agyNarrowWrapped = [
  'Accessing workspace:',
  '/home/user/proj',
  'Do you trust the contents of this',
  'project?',
  'Antigravity CLI requires permission to',
  'read, edit, and execute files here.',
  '> Yes, I trust this folder',
  '  No, exit',
  '  ↑/↓ Navigate · enter Confirm',
].join('\n')
assert.equal(question(agyNarrowWrapped), 'Do you trust the contents of this project?')
assert.equal(questionText(question(agyNarrowWrapped)), '你信任这个项目的内容吗？')
assert.ok(promptBlock(agyNarrowWrapped)?.nonToolKind === 'trust')

const agyBoxedFixture = readFileSync(fileURLToPath(new URL('../../internal/convo/testdata/menu-parity/agy-boxed-trust.txt', import.meta.url)), 'utf8')
assert.equal(questionText(question(agyBoxedFixture)), '你信任这个项目的内容吗？')
assert.ok(promptBlock(agyBoxedFixture)?.nonToolKind === 'trust')

// 11. Free-text input policy: hidden for non-tool startup menus, KEPT for tool approvals & AskUserQuestion.
assert.equal(isNonToolStartupMenu(codexUpScreen, 'codex'), true)
assert.equal(isNonToolStartupMenu(claudeAppScreen, 'claude'), false, 'Claude tool approval must keep free-text / amend input')
assert.equal(isNonToolStartupMenu(subScreen, 'claude'), false, 'Claude subagent approval must keep input')
const claudeAskQ = [
  '──────────────────────────────────────',
  '☐ Layout',
  'Which layout do you prefer?',
  '❯ 1. Single column',
  '  2. Two columns',
  '  3. Type something.',
  'Enter to select · ↑/↓ to navigate · Esc to cancel',
].join('\n')
assert.equal(isNonToolStartupMenu(claudeAskQ, 'claude'), false, 'AskUserQuestion must keep input')
// 11b (Review2 P3 #6a): Claude AskUserQuestion asking "Do you trust this workspace?"
// with "Type something." MUST NOT be treated as a non-tool startup trust card and
// MUST keep the free-text input in ReplyDialog!
const claudeAskTrustWithTab = [
  '──────────────────────────────────────',
  '☐ Scope',
  'Do you trust this workspace?',
  '❯ 1. Yes',
  '  2. No',
  '  3. Type something.',
  'Enter to select · ↑/↓ to navigate · Esc to cancel',
].join('\n')
assert.equal(asksQuestion(claudeAskTrustWithTab), true)
assert.equal(promptBlock(claudeAskTrustWithTab), null, 'AskUserQuestion asking trust with tab header must not produce trust promptBlock')
assert.equal(isNonToolStartupMenu(claudeAskTrustWithTab, 'claude'), false, 'AskUserQuestion asking trust must keep free-text input')

const claudeAskTrustNoTab = [
  '──────────────────────────────────────',
  'Do you trust this workspace?',
  '❯ 1. Yes',
  '  2. No',
  '  3. Type something.',
  'Enter to select · ↑/↓ to navigate · Esc to cancel',
].join('\n')
assert.equal(asksQuestion(claudeAskTrustNoTab), true)
assert.equal(promptBlock(claudeAskTrustNoTab), null, 'AskUserQuestion asking trust without tab header must not produce trust promptBlock')
assert.equal(isNonToolStartupMenu(claudeAskTrustNoTab, 'claude'), false, 'AskUserQuestion asking trust without tab header must keep free-text input')

// 11c (Review2 P3 #6b): Codex plan confirmation whose plan body mentions
// "Add a Sign in with GitHub button." or "Please sign in to continue." MUST NOT
// have its "Implement this plan?" title replaced by a login heading.
const codexPlanWithSignIn = [
  '  Proposed Plan',
  '  1. Add a Sign in with GitHub button.',
  '  2. Wire the OAuth callback handler.',
  '',
  '  Implement this plan?',
  '› 1. Yes, implement this plan',
  '  2. No, stay in Plan mode',
  '  enter to confirm · esc to cancel',
].join('\n')
assert.equal(codexAsk(codexPlanWithSignIn), null, 'Codex plan confirmation with "Sign in with GitHub" in plan body must not parse as relogin')
assert.equal(question(codexPlanWithSignIn), 'Implement this plan?')
assert.equal(isNonToolStartupMenu(codexPlanWithSignIn, 'codex'), false, 'Codex plan confirmation must not be treated as non-tool startup menu')

const codexPlanWithExplicitSignIn = [
  '  Proposed Plan',
  '  - Show a banner saying Please sign in to continue.',
  '',
  '  Implement this plan?',
  '› 1. Yes, implement this plan',
  '  2. No, stay in Plan mode',
  '  enter to confirm · esc to cancel',
].join('\n')
assert.equal(codexAsk(codexPlanWithExplicitSignIn), null, 'Codex plan confirmation with "Please sign in to continue" in plan body must not parse as relogin')
assert.equal(question(codexPlanWithExplicitSignIn), 'Implement this plan?')
assert.equal(isNonToolStartupMenu(codexPlanWithExplicitSignIn, 'codex'), false)
const codexRun = [
  'Would you like to run the following command?',
  '  $ npm test',
  '› 1. Yes, proceed (y)',
  '  2. No, and tell Codex what to do differently (esc)',
  'Press enter to confirm or esc to cancel',
].join('\n')
assert.equal(isNonToolStartupMenu(codexRun, 'codex'), false, 'Codex tool approval must keep input')
assert.equal(terminalOnlyStartupReason('Please sign in to continue.\nOpen this link in your browser: https://example.com/oauth'), 'relogin')
assert.equal(terminalOnlyStartupReason('Connect a provider\nEnter your API key to begin.'), 'setup')
// Codex 0.177 trust: both promptBlock and codexAsk read the description and
// path, so the card must show only one of them (it showed both, stacked).
{
  const scr = readFileSync(fileURLToPath(new URL('../../internal/web/testdata/trust-screens/codex-0.177-trust.txt', import.meta.url)), 'utf8')
  assert.ok(promptBlock(scr), 'Codex 0.177 trust prompt parses as a promptBlock')
  const rd = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
  assert.ok(rd.includes("opts.length > 0 && !block && asked && asked.kind !== 'question'"), 'InlineReply: Codex lines only without a promptBlock')
  assert.ok(rd.includes("{!block && cx && cx.kind !== 'question'"), 'chat card: Codex lines only without a promptBlock')
}
console.log('claude 2.1.346, codex 0.177, agy wrapped/boxed & non-tool input guards: ok')
