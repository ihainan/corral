import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const repoRoot = join(here, '..', '..')

function transpileDataUrl(relPath, replacements = {}) {
  let src = readFileSync(join(repoRoot, relPath), 'utf8')
  for (const [from, to] of Object.entries(replacements)) {
    src = src.replaceAll(from, to)
  }
  const js = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

const screenDecorUrl = transpileDataUrl('web/src/terminal/screenDecor.ts')
const menuUrl = transpileDataUrl('web/src/terminal/menu.ts', {
  "'./screenDecor'": `'${screenDecorUrl}'`,
})

const { checkDialogReady, choices, menuPromptSame } = await import(menuUrl)

const ocPermPlain = [
  '  ┃',
  '  ┃  △ Permission required',
  '  ┃',
  '  ┃  $ touch perm-probe',
  '  ┃',
  '  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm',
  '  ┃                                                  ~/proj',
].join('\n')

const ocPermAnsi = ocPermPlain.replace('Allow once', '\x1b[7mAllow once\x1b[0m')

const ocAskScreen = [
  '  ┃  Which color should we pick?',
  '  ┃  ❯ 1. Red',
  '  ┃    2. Blue',
  '  ┃    3. Type your own answer',
  '  ┃',
  '  ┃  ↑↓ select  enter submit  esc dismiss',
  '  ┃                                   ~/proj',
].join('\n')

// 1. P1-04: OpenCode horizontal ANSI choices parse from ansi_text, while plain text returns [].
{
  const plainOpts = choices(ocPermPlain, 'opencode')
  assert.equal(plainOpts.length, 0, 'plain OpenCode horizontal screen without ANSI SGR must yield 0 choices')

  const ansiOpts = choices(ocPermAnsi, 'opencode')
  assert.equal(ansiOpts.length, 3, 'ANSI OpenCode horizontal screen must yield 3 choices')
  assert.deepEqual(
    ansiOpts.map((c) => c.label),
    ['Allow once', 'Always allow', 'Reject'],
  )
  assert.deepEqual(ansiOpts[0].keys, ['enter'])
  assert.deepEqual(ansiOpts[1].keys, ['right', 'enter'])
  assert.deepEqual(ansiOpts[2].keys, ['right', 'right', 'enter'])

  const rd = checkDialogReady('opencode', ocPermAnsi)
  assert.equal(rd.ready, true, 'checkDialogReady(opencode, ANSI perm) must be ready')
  assert.equal(rd.selected, 0)
}

// 2. P1-03 & P1-05: Go <-> TS parity for OpenCode ┃-framed numbered question menu,
//    missing-footer rejection, trailing new-card "┃" boundary rejection, and dangling empty "┃".
{
  const rdAsk = checkDialogReady('opencode', ocAskScreen)
  assert.equal(rdAsk.ready, true, 'checkDialogReady(opencode, ┃ numbered question) must be ready')
  assert.equal(rdAsk.selected, 0)
  assert.equal(rdAsk.choices.length, 3)
  assert.deepEqual(
    rdAsk.choices.map((c) => c.label),
    ['Red', 'Blue', 'Type your own answer'],
  )
  assert.equal(rdAsk.subject, 'Which color should we pick?')

  const askOpts = choices(ocAskScreen, 'opencode')
  assert.equal(askOpts.length, 3, 'choices(opencode, ┃ numbered question) must return 3 choices')
  assert.equal(menuPromptSame(ocAskScreen, ocAskScreen, 'opencode'), true, 'menuPromptSame must match identical ┃ question screens')

  // Missing footer -> not ready.
  const noFooter = [
    '  ┃  Which color should we pick?',
    '  ┃  ❯ 1. Red',
    '  ┃    2. Blue',
  ].join('\n')
  assert.equal(checkDialogReady('opencode', noFooter).ready, false, 'missing footer must fail readiness')

  // Trailing blank gap followed by newly-starting "  ┃" card -> NOT ready and 0 choices!
  const trailingNewCard = ocAskScreen + '\n\n  ┃\n'
  assert.equal(checkDialogReady('opencode', trailingNewCard).ready, false, 'trailing new-card ┃ must fail readiness')
  assert.equal(choices(trailingNewCard, 'opencode').length, 0, 'trailing new-card ┃ must yield 0 choices')

  // Dangling empty "  ┃" without path footer -> NOT ready.
  const danglingBar = [
    '  ┃  Which color should we pick?',
    '  ┃  ❯ 1. Red',
    '  ┃    2. Blue',
    '  ┃  ↑↓ select  enter submit  esc dismiss',
    '  ┃',
  ].join('\n')
  assert.equal(checkDialogReady('opencode', danglingBar).ready, false, 'dangling empty ┃ without path footer must fail readiness')
}

// 3. P1-04: Verify ReplyDialog.tsx wires screen.ansi_text || screen.text and !screen?.instance_id on ocLiveOnly.
{
  const replySrc = readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'ReplyDialog.tsx'), 'utf8')
  assert.ok(
    replySrc.includes('choices(screen.ansi_text || screen.text, target.agent)'),
    'ReplyDialog.tsx useReply must pass screen.ansi_text || screen.text into choices()',
  )
  assert.ok(
    replySrc.includes("const ocLiveOnly = target.agent === 'opencode' && !!target.live && !screen?.instance_id"),
    'ReplyDialog.tsx InlineReply must gate ocLiveOnly by !screen?.instance_id so V2=on renders buttons and V2=off stays unchanged',
  )
}

console.log('test-screenmatch-phase5: ok')
