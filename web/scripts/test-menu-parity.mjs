import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const repoRoot = join(here, '..', '..')
const parityDir = join(repoRoot, 'internal', 'convo', 'testdata', 'menu-parity')

const screenDecorSrc = readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'screenDecor.ts'), 'utf8')
const screenDecorJs = ts.transpileModule(screenDecorSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const screenDecorUrl = `data:text/javascript;base64,${Buffer.from(screenDecorJs).toString('base64')}`

const menuSrc = readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'menu.ts'), 'utf8').replace(
  "'./screenDecor'",
  `'${screenDecorUrl}'`,
)
const menuJs = ts.transpileModule(menuSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const { choices, codexAsk, codexMenu, menuPromptSame, refineCodexChoiceLabel } = await import(
  `data:text/javascript;base64,${Buffer.from(menuJs).toString('base64')}`,
)

const cases = JSON.parse(readFileSync(join(parityDir, 'cases.json'), 'utf8'))
assert.ok(cases.length >= 6, `expected >= 6 shared parity cases, got ${cases.length}`)

for (const tc of cases) {
  const screen = readFileSync(join(parityDir, tc.file), 'utf8')
  const got = choices(screen, tc.agent)
  assert.equal(
    got.length,
    tc.labels.length,
    `${tc.name}: frontend option count ${got.length} != backend expected ${tc.labels.length} (${JSON.stringify(got)})`,
  )
  for (let i = 0; i < tc.labels.length; i++) {
    const raw = (got[i].rawLabel ?? got[i].label).split('\t')[0].replace(/\s+/g, ' ').trim()
    assert.equal(raw, tc.labels[i], `${tc.name}: option[${i}] rawLabel mismatch`)
    assert.ok(Array.isArray(got[i].keys) && got[i].keys.at(-1) === 'enter', `${tc.name}: option[${i}] must navigate via arrow+enter`)
  }
  // Verify the selected option has keys = ['enter'] (0 arrow steps).
  assert.deepEqual(got[tc.selected].keys, ['enter'], `${tc.name}: selected option ${tc.selected} must map to ['enter']`)
  if (tc.agent === 'codex') {
    const cm = codexMenu(screen)
    assert.equal(cm.scrolled, !!tc.scrolled, `${tc.name}: codexMenu.scrolled mismatch`)
  }
}

// Verify Codex cross-width prompt identity, wrapped 40-col codexAsk, commandClipped, and log refinement.
{
  const wideCJK = readFileSync(join(parityDir, '../codex-width/0.177.4-142x40-exec-cjk-visible.txt'), 'utf8')
  const narrowCJK = readFileSync(join(parityDir, '../codex-width/0.177.4-40x40-exec-cjk-visible.txt'), 'utf8')
  const narrowPath = readFileSync(join(parityDir, '../codex-width/0.177.4-40x40-exec-long-path-visible.txt'), 'utf8')
  const veryLong40 = readFileSync(join(parityDir, '../codex-width/0.177.4-40x40-exec-very-long-visible.txt'), 'utf8')
  assert.equal(menuPromptSame(wideCJK, narrowCJK, 'codex'), true, 'TS menuPromptSame must match same Codex prompt across widths')
  assert.equal(menuPromptSame(wideCJK, narrowPath, 'codex'), false, 'TS menuPromptSame must reject different Codex commands')
  const cx40 = codexAsk(narrowCJK)
  assert.ok(cx40 && cx40.kind === 'run', 'codexAsk must parse 40-col wrapped Would you like to run header')
  assert.equal(cx40.question, 'Would you like to run the following command?')
  const cxLong = codexAsk(veryLong40)
  assert.ok(cxLong && cxLong.kind === 'run' && cxLong.scrolled && cxLong.commandClipped, 'codexAsk must mark elided 40x40 very-long as scrolled + commandClipped')
  assert.equal(
    refineCodexChoiceLabel(
      "Yes, and don't ask again for commands that start with `mkdir -p /home/alice/ backup` (p)",
      'mkdir -p /home/alice/backup && cp .env /home/alice/backup/env.bak',
    ),
    "Yes, and don't ask again for commands that start with `mkdir -p /home/alice/backup` (p)",
  )
  assert.equal(
    refineCodexChoiceLabel(
      "Yes, and don't ask again for commands that start with `touch /home/alice/ proj…",
      'touch /home/alice/projects/file.txt',
    ),
    "Yes, and don't ask again for commands that start with `touch /home/alice/proj…",
  )
}

// Verify multi-select opt1 navigates to Submit in exactly 4 down presses + enter.
{
  const multiOpt1 = readFileSync(join(parityDir, 'claude-multiselect-opt1.txt'), 'utf8')
  const got = choices(multiOpt1, 'claude')
  const submitChoice = got.find((c) => (c.rawLabel ?? c.label) === 'Submit')
  assert.ok(submitChoice, 'claude-multiselect-opt1 must include Submit option')
  assert.deepEqual(
    submitChoice.keys,
    ['down', 'down', 'down', 'down', 'enter'],
    `claude-multiselect-opt1 Submit keys = ${JSON.stringify(submitChoice.keys)}, want 4x down + enter`,
  )
}

// Verify ReplyDialog sends `choice` on Enter replies, handles menu_unreadable in both structured and fallback cards, and askCard uses askRefusalText.
const replySrc = readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'ReplyDialog.tsx'), 'utf8')
const askCardSrc = readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'askCard.tsx'), 'utf8')
const i18nSrc = readFileSync(join(repoRoot, 'web', 'src', 'i18n.ts'), 'utf8')
assert.match(replySrc, /choice\?: string/, 'ReplyDialog must include optional choice in reply payload')
assert.match(replySrc, /e\.code === 'menu_unreadable'/, 'ReplyDialog must handle 409 menu_unreadable')
assert.equal(
  (replySrc.match(/\{changed === 'menu' \|\| changed === 'unreadable' \? \(/g) ?? []).length,
  3,
  'ReplyDialog and both InlineReply branches (structured and fallback) must handle changed === unreadable',
)
assert.match(askCardSrc, /askRefusalText\(e\)/, 'useDrive must map refused ApiError via askRefusalText rather than hardcoding reply.changed')
assert.match(i18nSrc, /'reply\.menuUnreadable':\s*'终端里的选项没读清，请在终端里操作'/, 'zh i18n must include menu_unreadable copy')
assert.match(i18nSrc, /'error\.menu_unreadable':\s*'终端里的选项没读清，请在终端里操作'/, 'zh i18n must include error.menu_unreadable copy')
assert.match(i18nSrc, /'error\.agent_changed':\s*'这个窗格已经不再运行这个智能体，没有发送。'/, 'zh i18n must include error.agent_changed copy')
assert.match(i18nSrc, /'error\.host_error':\s*'主机没有回应，请稍后重试。'/, 'zh i18n must include error.host_error copy')

console.log(`menu parity tests (${cases.length} shared fixtures): ok`)
