import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTS(relPath, replacements = []) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [pattern, rep] of replacements) src = src.replace(pattern, rep)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const screenDecorJs = ts.transpileModule(
  readFileSync(fileURLToPath(new URL('../src/terminal/screenDecor.ts', import.meta.url)), 'utf8'),
  { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
).outputText
const screenDecorUrl = `data:text/javascript;base64,${Buffer.from(screenDecorJs).toString('base64')}`
const { choices, devinAsk } = await loadTS('../src/terminal/menu.ts', [["'./screenDecor'", `'${screenDecorUrl}'`]])
const { lasting, choiceText, questionText } = await loadTS('../src/terminal/askText.ts', [
  [/import \{ getLang, t \} from '\.\.\/i18n'/, `const getLang = () => globalThis.__testLang ?? 'zh-CN'; const t = (k) => k;`],
  ["import askTextData from './askTextData.json'", `const askTextData = ${readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8')};`],
])
const { reconcileAgentStatus } = await loadTS('../src/terminal/sideState.ts')

function fixture(name) {
  return readFileSync(
    fileURLToPath(new URL(`../../internal/convo/testdata/devin-screens/${name}`, import.meta.url)),
    'utf8',
  )
}

// 1. Devin is no longer read-only in AgentsChat.tsx & newAgent.tsx passes initial prompt.
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.equal(chatSrc.includes('convo.devinReadOnly'), false, 'Devin must no longer be marked read-only in AgentsChat.tsx')
assert.equal(/canPress\s*=.*!devin/.test(chatSrc), false, 'canPress must not exclude Devin')
assert.match(chatSrc, /convo\.bind\.agent === 'devin'/, 'viaConvo / live fallback must include Devin')

const newAgentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
assert.equal(/firstField\s*=\s*kind === 'devin'\s*\?\s*null/.test(newAgentSrc), false, 'first message field must be available for Devin')
assert.match(newAgentSrc, /prepareConversationSendText\(\{ rawText: snap\.useFirst, hostId: intentHostId, agent: 'devin' \}\)/, 'new Devin must expand attachment/paste labels via prepareConversationSendText')
assert.match(newAgentSrc, /(?:snap\.)?useKind === 'devin' && !(?:snap\.)?useResume && (?:devinExpandedPrompt|(?:snap\.useFirst|first)\.trim\(\)) \? \{ prompt: (?:devinExpandedPrompt|(?:snap\.useFirst|first)\.trim\(\)) \}/, 'new Devin must pass expanded initial prompt via startup arg body.prompt')

// 2. Sidebar & conversation status reconciliation upgrades Devin waiting -> blocked ("等你").
const rec = reconcileAgentStatus({
  herdrStatus: 'working',
  herdrRawStatus: 'working',
  convoLive: true,
  convoAgent: 'devin',
  convoStatus: 'waiting',
  convoWaitingFor: 'permission prompt',
})
assert.equal(rec.sideStatus, 'blocked', 'Devin approval wait must surface as blocked in sidebar/mobile list')
assert.equal(rec.viewStatus, 'blocked', 'Devin approval wait must surface as blocked in conversation view')

// 3. Devin approval menu parsing (wide & narrow exec, edit, cursor on Deny).
for (const name of ['04-approve-exec.txt', '04b-approve-exec-narrow.txt']) {
  const ask = devinAsk(fixture(name))
  assert.ok(ask, `${name} should parse as DevinAsk`)
  assert.equal(ask.kind, 'exec')
  assert.equal(ask.title, 'Running command')
  assert.equal(ask.selected, 0)
  assert.equal(ask.canEdit, true)
  assert.deepEqual(
    ask.options.map((o) => o.label),
    ['Allow', 'Accept edits mode', 'Bypass mode', 'Deny'],
  )
  assert.equal(ask.options[0].desc, 'Write(~/projects/demo)')
  assert.deepEqual(ask.options[0].keys, ['enter'])
  assert.deepEqual(ask.options[1].keys, ['down', 'enter'])
  assert.deepEqual(ask.options[2].keys, ['down', 'down', 'enter'])
  assert.deepEqual(ask.options[3].keys, ['down', 'down', 'down', 'enter'])
  assert.deepEqual(choices(fixture(name), 'devin'), ask.options)
}

const editAllow = devinAsk(fixture('07-approve-edit.txt'))
assert.ok(editAllow)
assert.equal(editAllow.kind, 'edit')
assert.equal(editAllow.title, 'Editing ./a.txt')
assert.equal(editAllow.lines.length, 2)
assert.match(editAllow.lines[0], /1 -\s+hello/)
assert.match(editAllow.lines[1], /1 \+\s+world/)
assert.equal(editAllow.selected, 0)

const editDeny = devinAsk(fixture('07b-approve-edit-deny-selected.txt'))
assert.ok(editDeny)
assert.equal(editDeny.selected, 3)
assert.deepEqual(editDeny.options[0].keys, ['up', 'up', 'up', 'enter'])
assert.deepEqual(editDeny.options[2].keys, ['up', 'enter'])
assert.deepEqual(editDeny.options[3].keys, ['enter'])

// Model picker and non-approval screens must never parse as approval menus.
for (const name of ['01-start.txt', '02-draft.txt', '03-working.txt', '06-done.txt', '10-model-picker.txt', '10b-model-picker-narrow.txt', '13-interrupted.txt']) {
  assert.equal(devinAsk(fixture(name)), null, `${name} must not parse as approval menu`)
}

// 4. Bypass mode high-risk classification & double confirmation.
assert.equal(lasting('Bypass mode'), 'danger', 'Bypass mode must be classified as high-risk danger')
assert.equal(lasting('Accept edits mode'), 'mode', 'Accept edits mode must require lasting mode confirmation')
assert.equal(lasting('Allow'), undefined)
assert.equal(lasting('Deny'), undefined)

globalThis.__testLang = 'zh-CN'
assert.match(choiceText('Bypass mode').text, /Bypass/)
assert.equal(questionText('Running command'), '要运行这条命令吗？')
assert.equal(questionText('Editing ./a.txt'), '要修改 ./a.txt 吗？')

const replySrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
assert.match(replySrc, /const danger = lasts === 'danger'/, 'ReplyDialog must flag danger options')
assert.match(replySrc, /is-danger/, 'ReplyDialog must apply red is-danger class for Bypass mode')
assert.match(replySrc, /convo\.askDangerConfirm/, 'ReplyDialog must show double-confirm prompt for Bypass mode')
assert.match(replySrc, /if \(o && lasting\(o\.label\) && !\(asked\?\.key === key && asked\.digest === digest\)\) return setAsked/, 'useConfirm must require second tap for lasting/danger choices')

// 5. Mobile width (390px) overflow safety & >= 44x44 touch targets on approval card.
const termCSS = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
assert.match(termCSS, /\.convo-ask\s*\{[^}]*min-width:\s*0;[^}]*max-width:\s*100%;/, '.convo-ask must constrain width to prevent horizontal overflow on 390px mobile')
assert.match(termCSS, /\.convo-ask-opt\s*\{[^}]*width:\s*100%;[^}]*min-height:\s*44px;/, '.convo-ask-opt must have >= 44px touch target height and full width')
assert.match(termCSS, /\.convo-ask-block\s*\{[^}]*max-height:[^;]+;[^}]*white-space:\s*pre-wrap;[^}]*overflow-wrap:\s*anywhere;[^}]*overflow:\s*auto;/, '.convo-ask-block must wrap and scroll internally without page overflow')
assert.match(termCSS, /\.convo-ask-opt\.is-danger\s+\.convo-ask-label\s*\{\s*color:\s*var\(--term-danger-text\);/, 'Bypass mode option label must be highlighted in red (--term-danger-text)')
assert.match(termCSS, /\.convo-ask-opt\.is-danger\.is-confirm\s*\{[^}]*var\(--term-danger-text\)/, 'Bypass mode double-confirmation must highlight in red')
assert.match(termCSS, /@media \(pointer: coarse\)\s*\{\s*\.term-root \.convo-ask-act\s*\{\s*height:\s*44px;/, 'Secondary card buttons must be 44px tall on touch screens')

// 6. Menu-changed conflict banner (P1 fix): message, reload action, and mobile/tablet layout safety.
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
assert.match(i18nSrc, /'reply\.menuChanged':\s*'菜单已变化，请重新选择'/, 'zh i18n must include menu_changed prompt')
assert.match(i18nSrc, /'reply\.rechoose':\s*'重新选择'/, 'zh i18n must include rechoose button label')
assert.match(i18nSrc, /'reply\.menuChanged':\s*'The menu changed\. Please choose again\.'/, 'en i18n must include menu_changed prompt')
assert.match(i18nSrc, /'reply\.rechoose':\s*'Choose again'/, 'en i18n must include rechoose button label')

assert.match(replySrc, /e\.code === 'menu_changed'[\s\S]{0,60}setChanged\('menu'\)/, 'useReply must transition to menu conflict state on menu_changed')
assert.match(replySrc, /changed === 'menu'[\s\S]{0,260}reply\.menuChanged[\s\S]{0,260}onClick=\{\(\) => void load\(\)\}[\s\S]{0,120}reply\.rechoose/, 'approval card must show conflict prompt and reload menu when rechoose is clicked')
assert.match(replySrc, /disabled=\{!screen \|\| busy \|\| changed === 'menu' \|\| changed === 'unreadable'(?: \|\| !!o\.truncated)?\}/, 'stale or unreadable approval buttons must be disabled until user clicks rechoose')
assert.match(termCSS, /\.convo-ask-conflict\s*\{[^}]*flex-wrap:\s*wrap;[^}]*min-width:\s*0;[^}]*max-width:\s*100%;/, 'conflict banner must wrap cleanly without horizontal overflow on 390/820/1180 viewports')
assert.match(termCSS, /\.convo-dock > \.convo-dock-ask\s*\{[^}]*flex:\s*0 1 auto;/, 'approval card dock must stay above composer without covering it')

// 7. Devin Phase 2: model & reasoning effort switching, read-only permission mode,
//    and 4-viewport responsive layout (390px phone bottom sheet; 820px/1180px/desktop popover;
//    >= 44px touch targets; no horizontal overflow; no hover dependence).
const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
assert.match(chatSrc, /canSwitchModel\(\{[^}]*\bdevin\b/, 'AgentsChat must pass devin to canSwitchModel')
assert.match(chatSrc, /canSwitchEffort\(\{[^}]*\bdevin\b/, 'AgentsChat must pass devin to canSwitchEffort')
assert.doesNotMatch(chatSrc, /const canMode\s*=\s*bound && \(!notClaude \|\| codex \|\| agy \|\| opencode \|\| devin\)/, 'Devin permission mode must stay read-only (not in canMode)')
assert.match(chatSrc, /devin \? `devin:\$\{cur\.s\.host_id\}`/, 'AgentsChat must cache Devin model list per host')
assert.match(convoSrc, /\(mode\?\.agy \|\| mode\?\.opencode \|\| mode\?\.devin\) && !modelMoved && effortMoved/, 'Conversation apply() must route Devin effort-only switches to effort.onPick')
assert.match(convoSrc, /\(mode\?\.agy \|\| mode\?\.opencode \|\| mode\?\.devin\) && toModel/, 'Conversation apply() must route Devin model+effort switches to model.onPick')
assert.match(i18nSrc, /'convo\.err\.devinPicker':/, 'zh/en i18n must include Devin picker error text')
assert.match(i18nSrc, /'convo\.err\.devinModelTimeout':/, 'zh/en i18n must include Devin timeout error text')
assert.match(i18nSrc, /'convo\.err\.devinCheckTerminal':/, 'zh/en i18n must include Devin check-terminal cleanup error text')
assert.match(i18nSrc, /'convo\.err\.devinConfirmUncertain':/, 'zh/en i18n must include Devin uncertain confirmation error text')
// The refusal wording moved to the shared send path (composer, review, broadcast).
const sendSrc = readFileSync(fileURLToPath(new URL('../src/terminal/conversationSend.ts', import.meta.url)), 'utf8')
assert.match(sendSrc, /e\.code === 'devin_check_terminal'/, 'conversation send refusal must map devin_check_terminal')
assert.match(sendSrc, /e\.code === 'devin_confirm_uncertain'/, 'conversation send refusal must map devin_confirm_uncertain')
assert.match(i18nSrc, /'convo\.effort\.none':/, 'i18n must include none effort label')
assert.match(i18nSrc, /'convo\.effort\.minimal':/, 'i18n must include minimal effort label')

// Mobile 390px uses bottom sheet (<= 640px); tablet 820/1180 and desktop use popover (> 640px).
assert.match(convoSrc, /setSheet\(matchMedia\('\(max-width: 640px\)'\)\.matches\)/, 'phone 390px must open bottom sheet while 820/1180/desktop open popover')
assert.match(termCSS, /\.convo-runs-pop\.is-portal:not\(\.is-sheet\)\s*\{[^}]*width:\s*320px;\s*max-width:\s*calc\(100vw - 24px\);/, 'popover on tablet/desktop must stay bounded within viewport')
assert.match(termCSS, /\.convo-runs-pop\.is-sheet\s*\{[^}]*width:\s*100%;\s*max-width:\s*100vw;\s*box-sizing:\s*border-box;[^}]*overflow-x:\s*hidden;/, 'mobile bottom sheet must never horizontally overflow 390px viewport')
assert.match(termCSS, /\.convo-models-label\s*\{[^}]*min-width:\s*0;\s*overflow-wrap:\s*anywhere;/, 'model labels must wrap cleanly without horizontal overflow')
assert.match(termCSS, /\.convo-models-desc\s*\{[^}]*min-width:\s*0;\s*overflow-wrap:\s*anywhere;/, 'model descriptions must wrap cleanly without horizontal overflow')
assert.match(termCSS, /\.convo-effort-track\s*\{[^}]*height:\s*44px;/, 'effort slider track must have >= 44px touch height')
assert.match(termCSS, /\.convo-runs-pop\.is-sheet \.convo-models-item,[\s\S]{0,160}min-height:\s*44px;/, 'bottom sheet model options and actions must be >= 44px tall')
assert.match(termCSS, /@media \(pointer: coarse\)\s*\{\s*\.convo-models-item,[\s\S]{0,160}min-height:\s*44px;/, 'touch devices (tablet/phone) must enforce >= 44px model picker tap targets')

// Devin 3000.16.11 command approval menu (wide & narrow wrapped footer/scope).
const exec16 = fixture('10-approve-exec-3000.16.11.txt')
const dv16 = devinAsk(exec16)
assert.ok(dv16, '3000.16.11 approval fixture must be parsed by devinAsk')
assert.equal(dv16.kind, 'exec')
assert.equal(dv16.title, 'Running command')
assert.equal(dv16.hasScopeSelector, true)
assert.deepEqual(dv16.lines, ['$ touch approved-by-devin.txt && ls -la approved-by-devin.txt'])
assert.deepEqual(
  dv16.options.map((o) => ({ label: o.label, desc: o.desc, keys: o.keys })),
  [
    { label: 'Allow', desc: 'Once · Exec(touch)', keys: ['enter'] },
    { label: 'Bypass mode', desc: undefined, keys: ['down', 'enter'] },
    { label: 'Deny', desc: undefined, keys: ['down', 'down', 'enter'] },
  ],
)
assert.equal(lasting('Bypass mode'), 'danger')

const narrow16 = [
  ' ● Running command',
  ' │ $ touch approved-by-devin.txt && ls -la',
  ' └ approved-by-devin.txt',
  '',
  '❭ Allow ← ◼◼◼◼ → Once',
  '    Exec(touch)',
  '  Bypass mode',
  '  Deny',
  '',
  '↑↓ select · ←→ 1-4 scope · e edit · ↵ confirm',
  '· esc cancel',
].join('\n')
const dvNarrow16 = devinAsk(narrow16)
assert.ok(dvNarrow16, 'narrow wrapped 3000.16.11 approval menu must be parsed')
assert.equal(dvNarrow16.options.length, 3)
assert.equal(dvNarrow16.options[0].label, 'Allow')
assert.equal(dvNarrow16.options[0].desc, 'Once · Exec(touch)')

// Round-2 fixture (11-approve-exec-r2.txt) & P1 scope-aware button label/confirm:
// When scope is Always / Session / Workspace (not Once), the button must NEVER
// say "允许这一次" and must require lasting double-confirmation!
const r2Once = fixture('11-approve-exec-r2.txt')
const dvR2Once = devinAsk(r2Once)
assert.ok(dvR2Once, 'r2 approval fixture must be parsed')
assert.equal(dvR2Once.options[0].label, 'Allow')
assert.equal(choiceText(dvR2Once.options[0].label).text, '允许这一次')
assert.equal(lasting(dvR2Once.options[0].label), undefined)

for (const [scope, wantZh] of [
  ['Always', '始终允许（永久）'],
  ['Session', '本次会话内始终允许'],
  ['Workspace', '此工作区内始终允许'],
]) {
  const widened = r2Once.replace('→ Once', `→ ${scope}`)
  const parsed = devinAsk(widened)
  assert.ok(parsed, `widened ${scope} approval must parse`)
  assert.equal(parsed.options[0].label, `Allow (${scope})`)
  assert.equal(choiceText(parsed.options[0].label).text, wantZh)
  assert.notEqual(choiceText(parsed.options[0].label).text, '允许这一次')
  assert.equal(lasting(parsed.options[0].label), 'rule', `Allow (${scope}) must require lasting confirmation`)
}

console.log('devin chat, approval & model tests: ok')
