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
const wrapWidthUrl = transpileDataUrl('web/src/terminal/wrapWidth.ts')
const askScreenUrl = transpileDataUrl('web/src/terminal/askScreen.ts', {
  "'./screenDecor'": `'${screenDecorUrl}'`,
  "'./wrapWidth'": `'${wrapWidthUrl}'`,
})
const menuUrl = transpileDataUrl('web/src/terminal/menu.ts', {
  "'./screenDecor'": `'${screenDecorUrl}'`,
})
const stubApiUrl = `data:text/javascript;base64,${Buffer.from('export class ApiError extends Error {}').toString('base64')}`
const ownWordsUrl = transpileDataUrl('web/src/terminal/ownWords.ts', {
  "'../api'": `'${stubApiUrl}'`,
})

const { readAskScreen, diagnoseAskScreen } = await import(askScreenUrl)
const { checkDialogReady, choices, codexAsk, devinAsk, promptBlock } = await import(menuUrl)
const { frame } = await import(ownWordsUrl)

// #1: Codex question body containing "Questions 9/9" must keep outer "Questions 2/2" header.
{
  const screen = [
    '  Questions 2/2',
    '  Which heading should we keep?',
    '  Questions 9/9',
    '  Pick one below.',
    '  › 1. Keep it',
    '    2. Use Appendix',
    '  tab to add notes | enter to submit answer',
  ].join('\n')

  const rd = checkDialogReady('codex', screen)
  assert.equal(rd.ready, true, '#1 checkDialogReady(codex) must be ready')
  assert.equal(rd.selected, 0)
  assert.equal(rd.choices.length, 2)
  assert.ok(rd.subject?.startsWith('Questions 2/2'), `#1 subject must start with Questions 2/2, got ${JSON.stringify(rd.subject)}`)

  const cx = codexAsk(screen)
  assert.ok(cx && cx.kind === 'question', '#1 codexAsk must classify as question')
  assert.equal(cx.index, 2)
  assert.equal(cx.total, 2)
  assert.ok(cx.question.includes('Which heading should we keep?'), '#1 codexAsk question must keep outer body')
}

// #2: Codex command preview containing "› 1. Example" and "Questions 9/9" must stay a run approval.
{
  const screen = [
    '  Would you like to run the following command?',
    '',
    "  $ cat <<'EOF'",
    '  › 1. Example',
    '  Questions 9/9',
    '  EOF',
    '',
    '  › 1. Yes, proceed (y)',
    '    2. No, and tell Codex what to do differently (esc)',
    '',
    '  Press enter to confirm or esc to cancel',
  ].join('\n')

  const rd = checkDialogReady('codex', screen)
  assert.equal(rd.ready, true, '#2 checkDialogReady(codex) must be ready')
  assert.ok(rd.subject?.startsWith('Would you like to run the following command?'), `#2 subject got ${JSON.stringify(rd.subject)}`)

  const cx = codexAsk(screen)
  assert.ok(cx && cx.kind === 'run', `#2 codexAsk must stay kind=run, got ${JSON.stringify(cx)}`)
  assert.equal(cx.question, 'Would you like to run the following command?')

  // Positive/negative footer gate for checkDialogReady(codex): missing footer must fail closed.
  const noFooter = screen.replace(/\n\n  Press enter to confirm or esc to cancel$/, '')
  const rdNoFoot = checkDialogReady('codex', noFooter)
  assert.equal(rdNoFoot.ready, false, 'checkDialogReady(codex) without footer must fail closed')
  assert.equal(rdNoFoot.reason, 'codex_missing_footer')
}

// #3: Claude Code quoted "──── / Bash command / echo previous" above real top rule must not merge into preview.
{
  const screen = [
    '● Example:',
    '────────────────────────────────────────────────────────────',
    'Bash command',
    '  echo previous',
    '',
    '────────────────────────────────────────────────────────────',
    'Bash command',
    '  pwd',
    '',
    'Do you want to proceed?',
    '❯ 1. Yes',
    '  2. No',
    '',
    'Esc to cancel',
  ].join('\n')

  const pb = promptBlock(screen)
  assert.ok(pb && pb.head === 'Bash command', `#3 promptBlock failed: ${JSON.stringify(pb)}`)
  assert.equal(pb.promptBody, 'pwd', `#3 promptBlock leaked quoted history: ${JSON.stringify(pb.promptBody)}`)

  const rd = checkDialogReady('claude', screen)
  assert.equal(rd.ready, true, '#3 checkDialogReady(claude) must be ready')
  assert.ok(!rd.subject?.includes('echo previous'), `#3 checkDialogReady subject leaked history: ${JSON.stringify(rd.subject)}`)
}

// #4: Claude Code single-line assistant reply "● main" below a finished dialog must NOT be skipped.
{
  const screen = [
    '────────────────────────────────────────────────────────────',
    '  Ask  Branch   Submit',
    '',
    '  │ Which branch should we check?',
    '',
    '❯ 1. main',
    '  2. release',
    '  3. Type something else',
    '',
    '  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel',
    '',
    '● main',
  ].join('\n')

  assert.equal(choices(screen, 'claude').length, 0, '#4 choices(claude) must reject stale dialog above ● main')
  assert.equal(readAskScreen(screen).kind, 'unknown', '#4 readAskScreen must reject stale dialog above ● main')
  assert.equal(checkDialogReady('claude', screen).ready, false, '#4 checkDialogReady must reject stale dialog above ● main')
  // ownWords.frame must not isolate the stale Ask dialog (so ● main remains in output).
  assert.ok(frame(screen, 80).includes('main'), '#4 ownWords.frame must keep assistant reply context')
  assert.equal(
    frame(screen, 80) === frame(screen.replace('\n\n● main', ''), 80),
    false,
    '#4 ownWords.frame must not treat single-line ● main as bottom agent list',
  )
}

// #5: Claude Code narrow-pane wrapped numbered continuation ("     1. ..." / "     3. ...") right above footer.
{
  const screenNum1 = [
    '────────────────────────────────────────────',
    '  Ask  Backup   Submit',
    '',
    '  │ Choose backup policy:',
    '',
    '❯ 1. Keep live volumes',
    '     Standard retention mode.',
    '  2. Archive old snapshots, including',
    '     1. Keep snapshot copies',
    '',
    '  Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')

  const opts1 = choices(screenNum1, 'claude')
  assert.equal(opts1.length, 2, `#5 screenNum1 choices must return 2 options, got ${JSON.stringify(opts1)}`)
  assert.equal(checkDialogReady('claude', screenNum1).ready, true, '#5 screenNum1 checkDialogReady must be ready')
  const ask1 = readAskScreen(screenNum1)
  assert.equal(ask1.kind, 'question', `#5 screenNum1 readAskScreen failed: ${JSON.stringify(diagnoseAskScreen(screenNum1))}`)
  assert.equal(ask1.options.length, 2, '#5 screenNum1 readAskScreen must have 2 options')

  const screenNum3 = screenNum1.replace('     1. Keep snapshot copies', '     3. Keep snapshot copies')
  const opts3 = choices(screenNum3, 'claude')
  assert.equal(opts3.length, 2, `#5 screenNum3 choices must return 2 options, got ${JSON.stringify(opts3)}`)
  assert.equal(checkDialogReady('claude', screenNum3).ready, true, '#5 screenNum3 checkDialogReady must be ready')
  const ask3 = readAskScreen(screenNum3)
  assert.equal(ask3.kind, 'question', `#5 screenNum3 readAskScreen failed: ${JSON.stringify(diagnoseAskScreen(screenNum3))}`)
  assert.equal(ask3.options.length, 2, `#5 screenNum3 readAskScreen fabricated option 3: ${JSON.stringify(ask3.options)}`)
}

// #6: OpenCode stale card above newly started empty "  ┃" card after blank line must be rejected.
{
  const screen = [
    '  ┃',
    '  ┃  \x1b[33m△ Permission required\x1b[0m',
    '  ┃',
    '  ┃  $ echo old',
    '  ┃',
    '  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm',
    '  ┃                                                  ~/sample-project',
    '',
    '  ┃',
  ].join('\n')

  assert.equal(choices(screen, 'opencode').length, 0, '#6 choices(opencode) must reject stale card above empty ┃')
  assert.equal(checkDialogReady('opencode', screen).ready, false, '#6 checkDialogReady(opencode) must fail closed')
}

// #7: OpenCode plain-text "[Reject]" bracket text in preview without ANSI highlight must be rejected.
{
  const screen = [
    '  ┃  △ Permission required',
    "  ┃  $ cat <<'EOF'",
    '  ┃   Allow once   Always allow   [Reject]',
  ].join('\n')

  assert.equal(choices(screen, 'opencode').length, 0, '#7 choices(opencode) must reject [Reject] without ANSI highlight')
  assert.equal(checkDialogReady('opencode', screen).ready, false, '#7 checkDialogReady(opencode) must fail closed')
}

// #8: OpenCode valid card with 1 blank "  ┃" row before same-card path footer must be accepted.
{
  const screen = [
    '  ┃',
    '  ┃  \x1b[33m△ Permission required\x1b[0m',
    '  ┃',
    '  ┃  $ pwd',
    '  ┃',
    '  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm',
    '  ┃',
    '  ┃                                                  ~/sample-project',
  ].join('\n')

  const opts = choices(screen, 'opencode')
  assert.equal(opts.length, 3, `#8 choices(opencode) must accept same-card blank ┃ row, got ${JSON.stringify(opts)}`)
  const rd = checkDialogReady('opencode', screen)
  assert.equal(rd.ready, true, '#8 checkDialogReady(opencode) must be ready')
  assert.equal(rd.selected, 0)
  assert.equal(rd.choices.length, 3)
}

// #9: Antigravity unfinished command preview with "› 1." and no footer must be rejected.
{
  const screen = [
    '────────────────',
    ' Run this command?',
    "   cat <<'EOF'",
    '   › 1. Preview only',
    '        7. Detail',
    '     2. Cancel',
  ].join('\n')

  assert.equal(choices(screen, 'agy').length, 0, '#9 choices(agy) must reject unfinished preview without footer')
  assert.equal(checkDialogReady('agy', screen).ready, false, '#9 checkDialogReady(agy) must fail closed')

  // Positive counterpart: same options WITH real Esc to cancel footer must succeed.
  const completeAgy = [
    '────────────────────────────────────────────────────────────',
    ' Run this command?',
    '   pwd',
    '',
    ' › 1. Yes',
    '   2. No',
    '',
    ' Esc to cancel',
  ].join('\n')
  const rdAgy = checkDialogReady('agy', completeAgy)
  assert.equal(rdAgy.ready, true, '#9 positive agy with Esc to cancel must be ready')
  assert.equal(rdAgy.choices.length, 2)
}

// #10: Devin display text with plain ASCII "enter confirm" must be rejected; real "↵ confirm" accepted.
{
  const badDevin = [
    ' ● Running command',
    ' └ $ pwd',
    '  Allow',
    '❭ Deny',
    '↑↓ select · enter confirm · esc cancel',
  ].join('\n')

  assert.equal(devinAsk(badDevin), null, '#10 devinAsk must reject plain ASCII enter confirm')
  assert.equal(choices(badDevin, 'devin').length, 0, '#10 choices(devin) must reject plain ASCII enter confirm')
  assert.equal(checkDialogReady('devin', badDevin).ready, false, '#10 checkDialogReady(devin) must fail closed')

  const goodDevin = badDevin.replace('enter confirm', '↵ confirm')
  const dv = devinAsk(goodDevin)
  assert.ok(dv && dv.selected === 1 && dv.options.length === 2, '#10 positive devinAsk with ↵ confirm must succeed')
  const rd = checkDialogReady('devin', goodDevin)
  assert.equal(rd.ready, true, '#10 positive checkDialogReady(devin) with ↵ confirm must be ready')
  assert.equal(rd.selected, 1)
}

// Cross-check all shared dialog-scope cases against checkDialogReady for Go/TS parity.
{
  const scopeCases = JSON.parse(
    readFileSync(join(repoRoot, 'internal', 'convo', 'testdata', 'dialog-scope', 'cases.json'), 'utf8'),
  )
  for (const tc of scopeCases) {
    const rd = checkDialogReady(tc.agent, tc.screen)
    assert.equal(
      rd.ready,
      tc.expect_ok,
      `dialog-scope/${tc.name}: TS checkDialogReady(${tc.agent}) ready=${rd.ready} (reason=${rd.reason}), want ${tc.expect_ok}`,
    )
    if (tc.expect_ok) {
      assert.equal(rd.selected, tc.selected, `dialog-scope/${tc.name}: selected mismatch`)
      assert.equal(rd.choices.length, tc.labels.length, `dialog-scope/${tc.name}: choice count mismatch`)
    }
  }
}

console.log('test-screenmatch-phase3: all 10 repros + positive checks + dialog-scope parity passed')
