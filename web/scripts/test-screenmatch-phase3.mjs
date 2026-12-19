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

// Cross-check all shared dialog-scope cases against checkDialogReady for Go/TS parity (full field-level checks).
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
      for (let i = 0; i < tc.labels.length; i++) {
        const raw = (rd.choices[i].rawLabel ?? rd.choices[i].label).split('\t')[0].trim()
        assert.equal(raw, tc.labels[i], `dialog-scope/${tc.name}: option[${i}] label mismatch`)
      }
      for (const bad of tc.forbidden_substrings ?? []) {
        assert.ok(!(rd.subject ?? '').includes(bad), `dialog-scope/${tc.name}: subject leaked ${bad}`)
      }
      for (const req of tc.required_subject_substrings ?? []) {
        assert.ok((rd.subject ?? '').includes(req), `dialog-scope/${tc.name}: subject missing ${req}`)
      }
    }
  }
}

// --- Round 2 Closures (P1-01 .. P1-12 + P2-02) ---

// P1-01: Codex "• Summary:" followed by blank line or horizontal rule must not let historical Questions 1/2 win.
{
  const screenBlank = [
    '• Summary:',
    '',
    '  Questions 1/2',
    '  Chose dev.',
    '',
    '  Questions 2/2',
    '  Which region?',
    '  › 1. West',
    '    2. East',
    '  tab to add notes | enter to submit answer',
  ].join('\n')
  const screenRule = [
    '• Summary:',
    '  Questions 1/2',
    '  Chose dev.',
    '────────────────────────────────',
    '  Questions 2/2',
    '  Which region?',
    '  › 1. West',
    '    2. East',
    '  tab to add notes | enter to submit answer',
  ].join('\n')
  for (const [label, scr] of [
    ['blank_after_summary', screenBlank],
    ['rule_above_active_q', screenRule],
  ]) {
    const rd = checkDialogReady('codex', scr)
    assert.equal(rd.ready, true, `P1-01 ${label}: checkDialogReady must be ready`)
    assert.ok(rd.subject?.startsWith('Questions 2/2\nWhich region?'), `P1-01 ${label}: subject=${JSON.stringify(rd.subject)}`)
    assert.ok(!rd.subject?.includes('Questions 1/2'), `P1-01 ${label}: leaked Questions 1/2`)
    const cx = codexAsk(scr)
    assert.ok(cx && cx.kind === 'question', `P1-01 ${label}: codexAsk=${JSON.stringify(cx)}`)
    assert.equal(cx.index, 2, `P1-01 ${label}: codexAsk index=${cx.index}`)
    assert.equal(cx.total, 2, `P1-01 ${label}: codexAsk total=${cx.total}`)
    assert.equal(cx.question, 'Which region?', `P1-01 ${label}: codexAsk question=${JSON.stringify(cx.question)}`)
  }
}

// P1-02: Codex command/edit approval with 4-space indent or direct diff --git containing Questions 9/9.
{
  const screen4 = [
    '  Would you like to run the following command?',
    '',
    "    $ cat <<'EOF'",
    '    › 1. Example',
    '    Questions 9/9',
    '    EOF',
    '',
    '  › 1. Yes, proceed (y)',
    '    2. No, and tell Codex what to do differently (esc)',
    '',
    '  Press enter to confirm or esc to cancel',
  ].join('\n')
  const rd4 = checkDialogReady('codex', screen4)
  assert.equal(rd4.ready, true, 'P1-02 4-space exec ready')
  assert.ok(rd4.subject?.startsWith('Would you like to run the following command?'), `P1-02 4-space subject=${JSON.stringify(rd4.subject)}`)
  const cx4 = codexAsk(screen4)
  assert.ok(cx4 && cx4.kind === 'run', `P1-02 4-space codexAsk must be run, got ${JSON.stringify(cx4)}`)

  const screenEdit4 = [
    '  Would you like to make the following edits?',
    '',
    '    Description: update section',
    '    Questions 9/9',
    '',
    '  › 1. Yes, proceed (y)',
    '    2. No, and tell Codex what to do differently (esc)',
    '',
    '  Press enter to confirm or esc to cancel',
  ].join('\n')
  const screenEditDiff = [
    '  Would you like to make the following edits?',
    '',
    '  diff --git a/file b/file',
    '  Questions 9/9',
    '',
    '  › 1. Yes, proceed (y)',
    '    2. No, and tell Codex what to do differently (esc)',
    '',
    '  Press enter to confirm or esc to cancel',
  ].join('\n')
  for (const [label, scr] of [
    ['edit_4space', screenEdit4],
    ['edit_diff_git', screenEditDiff],
  ]) {
    const rd = checkDialogReady('codex', scr)
    assert.equal(rd.ready, true, `P1-02 ${label}: checkDialogReady`)
    assert.ok(rd.subject?.startsWith('Would you like to make the following edits?'), `P1-02 ${label}: subject=${JSON.stringify(rd.subject)}`)
    const cx = codexAsk(scr)
    assert.ok(cx && cx.kind === 'edits', `P1-02 ${label}: codexAsk must be edits, got ${JSON.stringify(cx)}`)
  }
}

// P1-03: Codex dangling separator footers and headerless bare options must fail closed.
{
  const base = ['  Questions 1/2', '  Which region?', '  › 1. West', '    2. East'].join('\n')
  for (const badTail of ['  |', '  ·', '  or', '  tab to add notes |']) {
    const rd = checkDialogReady('codex', `${base}\n${badTail}`)
    assert.equal(rd.ready, false, `P1-03 bad footer ${JSON.stringify(badTail)} must fail closed`)
  }
  const headerless = ['  › 1. West', '    2. East', '  tab to add notes | enter to submit answer'].join('\n')
  assert.equal(checkDialogReady('codex', headerless).ready, false, 'P1-03 headerless Codex bare options must fail closed')
}

// P1-04: Claude double cursor, missing footer, and scrolled-off footer webfetch fixture must fail closed.
{
  const dblCursor = [
    '────────────────────────────────────────────────────────────',
    'Bash command',
    '  pwd',
    '',
    'Do you want to proceed?',
    '❯ 1. Yes',
    '  2. No',
    '❯ 3. Always',
    '',
    'Esc to cancel',
  ].join('\n')
  assert.equal(checkDialogReady('claude', dblCursor).ready, false, 'P1-04 double cursor must fail closed')

  const noFooter = [
    '────────────────────────────────────────────────────────────',
    'Bash command',
    '  pwd',
    '',
    'Do you want to proceed?',
    '❯ 1. Yes',
    '  2. No',
  ].join('\n')
  assert.equal(checkDialogReady('claude', noFooter).ready, false, 'P1-04 missing footer must fail closed')

  const webfetchRaw = readFileSync(
    join(repoRoot, 'internal', 'convo', 'testdata', 'prompt-wrap', '2.1.334-44x40-webfetch-long-visible.txt'),
    'utf8',
  )
  assert.equal(checkDialogReady('claude', webfetchRaw).ready, false, 'P1-04 scrolled-off webfetch fixture must fail closed')
}

// P1-05: Claude shrink-pane narrower active rule under 72-col history AND equal-width 72-col heredoc rule.
{
  const narrowActiveUnderWideHistory = [
    '● Example:',
    '─'.repeat(72),
    'Bash command',
    '  echo previous',
    '',
    '─'.repeat(44),
    'Bash command',
    '  pwd',
    '',
    'Do you want to proceed?',
    '❯ 1. Yes',
    '  2. No',
    '',
    'Esc to cancel',
  ].join('\n')
  const pb1 = promptBlock(narrowActiveUnderWideHistory)
  assert.ok(pb1 && pb1.promptBody === 'pwd', `P1-05 narrow active rule leaked history: ${JSON.stringify(pb1)}`)
  const rd1 = checkDialogReady('claude', narrowActiveUnderWideHistory)
  assert.equal(rd1.ready, true, 'P1-05 narrow active rule must be ready')
  assert.ok(!rd1.subject?.includes('echo previous'), `P1-05 subject leaked history: ${JSON.stringify(rd1.subject)}`)

  const equalWidthHeredoc = [
    '─'.repeat(72),
    'Bash command',
    '',
    "  cat <<'EOF'",
    '─'.repeat(72),
    'Bash command',
    '  echo hello',
    '  EOF',
    '',
    'Do you want to proceed?',
    '❯ 1. Yes',
    '  2. No',
    '',
    'Esc to cancel',
  ].join('\n')
  const pb2 = promptBlock(equalWidthHeredoc)
  assert.ok(
    pb2 && pb2.promptBody.includes("cat <<'EOF'") && pb2.promptBody.includes('echo hello'),
    `P1-05 equal-width 72-col heredoc truncated: ${JSON.stringify(pb2)}`,
  )
  const rd2 = checkDialogReady('claude', equalWidthHeredoc)
  assert.equal(rd2.ready, true)
  assert.ok(rd2.subject?.includes("cat <<'EOF'"), `P1-05 equal-width heredoc subject truncated: ${JSON.stringify(rd2.subject)}`)
}

// P1-06: Claude bottom subagent switcher vs assistant replies (Select branch option, bg task bar, two solid replies, real 2-row switcher).
{
  const selectBranchReply = [
    '────────────────────────────────────────────────────────────',
    '  Ask  Branch   Submit',
    '',
    '  │ Which action?',
    '',
    '❯ 1. main',
    '  2. release',
    '  3. Select branch',
    '',
    '  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel',
    '',
    '● main',
  ].join('\n')
  assert.equal(checkDialogReady('claude', selectBranchReply).ready, false, 'P1-06 Select branch + ● main must fail closed')
  assert.equal(readAskScreen(selectBranchReply).kind, 'unknown', 'P1-06 Select branch + ● main askScreen must be unknown')
  assert.notEqual(frame(selectBranchReply, 80), frame(selectBranchReply.replace('\n\n● main', ''), 80), 'P1-06 ownWords must not skip ● main')

  const bgTaskReply = `${selectBranchReply}\n  1 background task · ↓ to manage`
  assert.equal(checkDialogReady('claude', bgTaskReply).ready, false, 'P1-06 ● main + bg task bar must fail closed')
  assert.notEqual(frame(bgTaskReply, 80), frame(selectBranchReply.replace('\n\n● main', ''), 80), 'P1-06 ownWords must not skip ● main + bg task bar')

  const twoSolidReplies = `${selectBranchReply}\n● Done.`
  assert.equal(checkDialogReady('claude', twoSolidReplies).ready, false, 'P1-06 ● main + ● Done. must fail closed')
  assert.notEqual(frame(twoSolidReplies, 80), frame(selectBranchReply.replace('\n\n● main', ''), 80), 'P1-06 ownWords must not skip two solid replies')

  const realSwitcher = [
    '────────────────────────────────────────────────────────────',
    '  Ask  Branch   Submit',
    '',
    '  │ Which action?',
    '',
    '❯ 1. main',
    '  2. release',
    '  3. Type something else',
    '',
    '  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel',
    '  ● main',
    '❯ ◯ writer  2s',
  ].join('\n')
  const rdReal = checkDialogReady('claude', realSwitcher)
  assert.equal(rdReal.ready, true, `P1-06 real 2-row subagent switcher must be ready, got ${JSON.stringify(rdReal)}`)
  assert.equal(rdReal.choices.length, 3)
  assert.equal(rdReal.selected, 0)
  const askReal = readAskScreen(realSwitcher)
  assert.equal(askReal.kind, 'question', `P1-06 readAskScreen must accept real 2-row switcher, got ${JSON.stringify(diagnoseAskScreen(realSwitcher))}`)
  assert.equal(askReal.options.length, 3)
}

// P1-08: Claude scrolled/truncated option lists (startNum > 1 and ↑/↓ arrows) with wrapped numbered continuation.
{
  const scrolledPlain = [
    '────────────────────────────────────────────',
    '  Ask  Backup   Submit',
    '',
    '  │ Choose backup policy:',
    '',
    '❯ 2. Keep',
    '  3. Archive',
    '     4. Keep snapshot copies',
    '',
    '  Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const scrolledArrows = [
    '────────────────────────────────────────────',
    '  Ask  Backup   Submit',
    '',
    '  │ Choose backup policy:',
    '',
    '↑ 2. Keep',
    '❯ ↓ 3. Archive',
    '     4. Keep snapshot copies',
    '',
    '  Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  for (const [label, scr, wantSel] of [
    ['scrolled_plain', scrolledPlain, 0],
    ['scrolled_arrows', scrolledArrows, 1],
  ]) {
    const rd = checkDialogReady('claude', scr)
    assert.equal(rd.ready, true, `P1-08 ${label}: checkDialogReady failed: ${JSON.stringify(rd)}`)
    assert.equal(rd.choices.length, 2, `P1-08 ${label}: fabricated option 4: ${JSON.stringify(rd.choices)}`)
    assert.equal(rd.selected, wantSel, `P1-08 ${label}: selected mismatch`)
    assert.deepEqual(rd.choices.map((c) => c.key), ['2', '3'])
    const ask = readAskScreen(scr)
    assert.equal(ask.kind, 'question', `P1-08 ${label}: readAskScreen failed: ${JSON.stringify(diagnoseAskScreen(scr))}`)
    assert.equal(ask.options.length, 2, `P1-08 ${label}: readAskScreen fabricated option 4`)
    assert.deepEqual(ask.options.map((o) => o.n), [2, 3])
  }
}

// P1-09: OpenCode dual-highlight and shared-bg reverse conflict must fail closed.
{
  const head = '  ┃\n  ┃  \x1b[33m△ Permission required\x1b[0m\n  ┃\n  ┃  $ pwd\n  ┃\n'
  const tail = '\n  ┃                                                  ~/sample-project'
  const dualBoldRev = `${head}  ┃   \x1b[7mAllow once\x1b[0m   \x1b[1;7mAlways allow\x1b[0m   Reject        ctrl+f fullscreen  ⇆ select  enter confirm${tail}`
  const sharedBgTwoRev = `${head}  ┃   \x1b[44;7mAllow once   Always allow\x1b[27m   Reject\x1b[m        ctrl+f fullscreen  ⇆ select  enter confirm${tail}`
  assert.equal(checkDialogReady('opencode', dualBoldRev).ready, false, 'P1-09 dual rev+bold must fail closed')
  assert.equal(checkDialogReady('opencode', sharedBgTwoRev).ready, false, 'P1-09 shared-bg two rev must fail closed')
}

// P1-10: OpenCode dangling empty bar, non-path output, and ~/enter confirm path.
{
  const base = [
    '  ┃',
    '  ┃  \x1b[33m△ Permission required\x1b[0m',
    '  ┃',
    '  ┃  $ pwd',
    '  ┃',
    '  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm',
  ].join('\n')
  assert.equal(checkDialogReady('opencode', `${base}\n  ┃`).ready, false, 'P1-10 dangling empty ┃ must fail closed')
  assert.equal(checkDialogReady('opencode', `${base}\n  ┃  exit code 0`).ready, false, 'P1-10 non-path exit code 0 must fail closed')
  assert.equal(checkDialogReady('opencode', `${base}\n  ┃  ~/enter confirm\n  ┃`).ready, false, 'P1-10 ~/enter confirm followed by ┃ must fail closed')
  assert.equal(checkDialogReady('opencode', `${base}\n  ┃  ~/enter confirm`).ready, true, 'P1-10 valid ~/enter confirm with no trailing ┃ must be ready')
}

// P1-11: Antigravity prose footer rejection and ↑/↓ / ↑↓ Navigate · enter Confirm support.
{
  const baseIncomplete = [
    '────────────────',
    ' Run this command?',
    "   cat <<'EOF'",
    '   › 1. Preview only',
    '        7. Detail',
    '     2. Cancel',
  ].join('\n')
  for (const fake of ['  1-3 files copied', '  Enter your name']) {
    assert.equal(choices(`${baseIncomplete}\n${fake}`, 'agy').length, 0, `P1-11 agy must reject ${fake}`)
    assert.equal(checkDialogReady('agy', `${baseIncomplete}\n${fake}`).ready, false, `P1-11 checkDialogReady(agy) must reject ${fake}`)
  }
  for (const goodFooter of [' ↑/↓ Navigate · enter Confirm', ' ↑↓ Navigate · enter Confirm']) {
    const scr = [
      '────────────────────────────────────────────────────────────',
      ' Run this command?',
      '   pwd',
      '',
      ' › 1. Yes',
      '   2. No',
      '',
      goodFooter,
    ].join('\n')
    const rd = checkDialogReady('agy', scr)
    assert.equal(rd.ready, true, `P1-11 agy numbered menu with ${goodFooter} must be ready`)
    assert.equal(rd.choices.length, 2)
    assert.equal(rd.selected, 0)
  }
  const agyBoxedNoSlash = readFileSync(
    join(repoRoot, 'internal', 'convo', 'testdata', 'menu-parity', 'agy-boxed-trust.txt'),
    'utf8',
  ).replace('↑/↓', '↑↓')
  assert.equal(checkDialogReady('agy', agyBoxedNoSlash).ready, true, 'P1-11 agy boxed trust with ↑↓ (no slash) must be ready')
}

// P1-12: Unknown/empty agent fails closed with unsupported_agent; OpenCode rejects cross-agent cursor box.
{
  const validClaude = '────────────────────────────────────────────────────────────\nBash command\n  pwd\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n'
  for (const ag of ['', 'other', 'pi']) {
    const rd = checkDialogReady(ag, validClaude)
    assert.equal(rd.ready, false, `P1-12 checkDialogReady(${JSON.stringify(ag)}) must fail closed`)
    assert.equal(rd.reason, 'unsupported_agent', `P1-12 reason must be unsupported_agent, got ${rd.reason}`)
  }
  const agyBoxed = readFileSync(
    join(repoRoot, 'internal', 'convo', 'testdata', 'menu-parity', 'agy-boxed-trust.txt'),
    'utf8',
  )
  assert.equal(choices(agyBoxed, 'opencode').length, 0, 'P1-12 choices(opencode) must reject agy cursor box')
  assert.equal(checkDialogReady('opencode', agyBoxed).ready, false, 'P1-12 checkDialogReady(opencode) must reject agy cursor box')
}

console.log('test-screenmatch-phase3: all 10 repros + Round 2 P1-01..P1-12 + dialog-scope parity passed')
