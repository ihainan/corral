import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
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
const { checkDialogReady, choices, codexAsk, devinAsk, menuPromptSame, promptBlock } = await import(menuUrl)
const { extractAskRegion, frame } = await import(ownWordsUrl)

function assertReadyExact(label, rd, wantSelected, wantSubject, wantChoices) {
  assert.equal(rd.ready, true, `${label}: expected ready=true, got ${JSON.stringify(rd)}`)
  assert.equal(rd.selected, wantSelected, `${label}: selected=${rd.selected}, want ${wantSelected}`)
  assert.equal(rd.subject, wantSubject, `${label}: subject mismatch`)
  assert.equal(rd.choices.length, wantChoices.length, `${label}: choice count mismatch`)
  for (let i = 0; i < wantChoices.length; i++) {
    const got = rd.choices[i]
    const w = wantChoices[i]
    assert.equal(got.key, w.key, `${label}: choices[${i}].key mismatch`)
    assert.equal(got.label, w.label, `${label}: choices[${i}].label mismatch`)
    assert.equal(got.rawLabel ?? got.label, w.rawLabel, `${label}: choices[${i}].rawLabel mismatch`)
    assert.equal(got.wrappedLabel ?? got.label, w.wrappedLabel, `${label}: choices[${i}].wrappedLabel mismatch`)
  }
}

// Mutation sanity check: corrupting subject or choices[1].label must fail assertReadyExact immediately.
{
  const baseRd = {
    ready: true,
    selected: 0,
    subject: 'Run this command?\npwd',
    choices: [
      { key: '1', label: 'Yes', rawLabel: 'Yes', wrappedLabel: 'Yes' },
      { key: '2', label: 'No', rawLabel: 'No', wrappedLabel: 'No' },
    ],
  }
  const want = [
    { key: '1', label: 'Yes', rawLabel: 'Yes', wrappedLabel: 'Yes' },
    { key: '2', label: 'No', rawLabel: 'No', wrappedLabel: 'No' },
  ]
  assert.throws(() => assertReadyExact('mutate_subject', { ...baseRd, subject: 'Run this command?\nrm -rf /' }, 0, baseRd.subject, want))
  assert.throws(() =>
    assertReadyExact(
      'mutate_choice1_label',
      { ...baseRd, choices: [baseRd.choices[0], { ...baseRd.choices[1], label: 'Always' }] },
      0,
      baseRd.subject,
      want,
    ),
  )
}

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

// Cross-check all 50 shared dialog-scope cases against dialog_ready_golden.json (full exact field-level parity with Go).
{
  const scopeCases = JSON.parse(
    readFileSync(join(repoRoot, 'internal', 'convo', 'testdata', 'dialog-scope', 'cases.json'), 'utf8'),
  )
  const golden = JSON.parse(
    readFileSync(join(repoRoot, 'internal', 'convo', 'testdata', 'dialog-scope', 'dialog_ready_golden.json'), 'utf8'),
  )
  assert.equal(Object.keys(golden).length, scopeCases.length, 'dialog_ready_golden.json entry count mismatch')

  function validateDialogScopeGolden(tc, want, rd) {
    assert.equal(
      rd.ready,
      tc.expect_ok,
      `dialog-scope/${tc.name}: TS checkDialogReady(${tc.agent}) ready=${rd.ready} (reason=${rd.reason}), want ${tc.expect_ok}`,
    )
    assert.equal(rd.ready, want.ready, `dialog-scope/${tc.name}: golden ready mismatch`)
    if (!tc.expect_ok) {
      assert.equal(rd.reason ?? '', want.reason, `dialog-scope/${tc.name}: golden reason mismatch`)
      assert.ok(want.reason.length > 0, `dialog-scope/${tc.name}: golden reason must be non-empty`)
      return
    }
    assert.equal(rd.selected, tc.selected, `dialog-scope/${tc.name}: selected mismatch`)
    assert.equal(rd.selected, want.selected, `dialog-scope/${tc.name}: golden selected mismatch`)
    assert.equal(rd.subject ?? '', want.subject, `dialog-scope/${tc.name}: golden exact subject mismatch`)
    assert.equal(rd.choices.length, tc.labels.length, `dialog-scope/${tc.name}: choice count mismatch`)
    assert.equal(rd.choices.length, want.choices.length, `dialog-scope/${tc.name}: golden choice count mismatch`)
    for (let i = 0; i < want.choices.length; i++) {
      const got = rd.choices[i]
      const wc = want.choices[i]
      const gotNum = got.exactLabel !== undefined && /^\d+$/.test(got.key) ? Number(got.key) : 0
      assert.equal(got.key, wc.key, `dialog-scope/${tc.name}: choices[${i}].key mismatch`)
      assert.equal(gotNum, wc.number, `dialog-scope/${tc.name}: choices[${i}].number mismatch`)
      assert.equal(got.label, wc.label, `dialog-scope/${tc.name}: choices[${i}].label mismatch`)
      assert.equal(got.label, tc.labels[i], `dialog-scope/${tc.name}: choices[${i}].label vs tc.labels mismatch`)
      assert.equal(got.rawLabel ?? got.label, wc.rawLabel, `dialog-scope/${tc.name}: choices[${i}].rawLabel mismatch`)
      assert.equal(got.wrappedLabel ?? got.label, wc.wrappedLabel, `dialog-scope/${tc.name}: choices[${i}].wrappedLabel mismatch`)
    }
    for (const bad of tc.forbidden_substrings ?? []) {
      assert.ok(!(rd.subject ?? '').includes(bad), `dialog-scope/${tc.name}: subject leaked ${bad}`)
    }
    for (const req of tc.required_subject_substrings ?? []) {
      assert.ok((rd.subject ?? '').includes(req), `dialog-scope/${tc.name}: subject missing ${req}`)
    }
  }

  for (const tc of scopeCases) {
    const want = golden[tc.name]
    assert.ok(want, `missing dialog_ready_golden.json entry for ${tc.name}`)
    const rd = checkDialogReady(tc.agent, tc.screen)
    validateDialogScopeGolden(tc, want, rd)
  }

  // Explicit mutation sanity check on shared matrix case claude_ask_multitab_user_numbered_list_repro:
  // corrupting rd.subject or rd.choices[1].label MUST fail validateDialogScopeGolden immediately.
  const reproTc = scopeCases.find((c) => c.name === 'claude_ask_multitab_user_numbered_list_repro')
  assert.ok(reproTc, 'missing claude_ask_multitab_user_numbered_list_repro in cases.json')
  const reproWant = golden[reproTc.name]
  const reproRd = checkDialogReady(reproTc.agent, reproTc.screen)
  assert.throws(
    () => validateDialogScopeGolden(reproTc, reproWant, { ...reproRd, subject: `${reproRd.subject}\ncorrupted` }),
    /golden exact subject mismatch/,
    'mutating rd.subject on shared matrix must fail immediately',
  )
  assert.throws(
    () =>
      validateDialogScopeGolden(reproTc, reproWant, {
        ...reproRd,
        choices: reproRd.choices.map((c, idx) => (idx === 1 ? { ...c, label: 'corrupted label' } : c)),
      }),
    /choices\[1\]\.label mismatch/,
    'mutating rd.choices[1].label on shared matrix must fail immediately',
  )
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
  assert.equal(menuPromptSame(agyBoxed, agyBoxed, 'opencode'), false, 'P3-01 menuPromptSame(opencode) must reject agy cursor box')
}

// --- Round 3 Final Closure Cases (P1-01..P1-11, P2-02, P3-01) ---

// R3 P1-01: Historical approval header in summary & no-blank Questions 1/2 above Questions 2/2, plus embedded Q9/9 under turn bullet.
{
  const summaryEdits = [
    '• Summary:',
    '',
    '  Would you like to make the following edits?',
    '',
    '  Questions 2/2',
    '  Which region?',
    '  › 1. West',
    '    2. East',
    '  tab to add notes | enter to submit answer',
  ].join('\n')
  const noBlankQ12 = [
    '• Summary:',
    '',
    '  Questions 1/2',
    '  Chose dev.',
    '  Questions 2/2',
    '  Which region?',
    '  › 1. West',
    '    2. East',
    '  tab to add notes | enter to submit answer',
  ].join('\n')
  const wantOpts = [
    { key: '1', label: 'West', rawLabel: 'West', wrappedLabel: 'West' },
    { key: '2', label: 'East', rawLabel: 'East', wrappedLabel: 'East' },
  ]
  for (const [label, scr] of [
    ['R3 P1-01 summary_edits_above_q22', summaryEdits],
    ['R3 P1-01 noblank_q12_above_q22', noBlankQ12],
  ]) {
    assertReadyExact(label, checkDialogReady('codex', scr), 0, 'Questions 2/2\nWhich region?', wantOpts)
    const cx = codexAsk(scr)
    assert.deepEqual(
      { kind: cx?.kind, index: cx?.index, total: cx?.total, question: cx?.question },
      { kind: 'question', index: 2, total: 2, question: 'Which region?' },
      `${label}: codexAsk mismatch`,
    )
  }

  const embeddedUnderBullet = [
    '• Assistant intro:',
    '',
    '  Questions 2/2',
    '  Which heading should we keep?',
    '  Questions 9/9',
    '  Pick one below.',
    '',
    '  › 1. Keep outer heading',
    '    2. Keep inner heading',
    '  tab to add notes | enter to submit answer',
  ].join('\n')
  assertReadyExact(
    'R3 P1-01 embedded_q99_under_bullet',
    checkDialogReady('codex', embeddedUnderBullet),
    0,
    'Questions 2/2\nWhich heading should we keep?\nQuestions 9/9\nPick one below.',
    [
      { key: '1', label: 'Keep outer heading', rawLabel: 'Keep outer heading', wrappedLabel: 'Keep outer heading' },
      { key: '2', label: 'Keep inner heading', rawLabel: 'Keep inner heading', wrappedLabel: 'Keep inner heading' },
    ],
  )
  const cxEmb = codexAsk(embeddedUnderBullet)
  assert.equal(cxEmb?.kind, 'question')
  assert.equal(cxEmb?.index, 2)
  assert.equal(cxEmb?.total, 2)
}

// R3 P1-02: "• Checking the project.\n────" directly above Codex approval header (no blank line).
{
  const prefix = '• Checking the project.\n────────────────────────────────\n'
  const wantApprovalOpts = [
    { key: '1', label: 'Yes, proceed (y)', rawLabel: 'Yes, proceed (y)', wrappedLabel: 'Yes, proceed (y)' },
    {
      key: '2',
      label: 'No, and tell Codex what to do differently (esc)',
      rawLabel: 'No, and tell Codex what to do differently (esc)',
      wrappedLabel: 'No, and tell Codex what to do differently (esc)',
    },
  ]
  const pwdScr =
    prefix +
    [
      '  Would you like to run the following command?',
      '',
      '  $ pwd',
      '',
      '  › 1. Yes, proceed (y)',
      '    2. No, and tell Codex what to do differently (esc)',
      '',
      '  Press enter to confirm or esc to cancel',
    ].join('\n')
  assertReadyExact(
    'R3 P1-02 bullet_rule_pwd',
    checkDialogReady('codex', pwdScr),
    0,
    'Would you like to run the following command?\n$ pwd',
    wantApprovalOpts,
  )
  assert.equal(codexAsk(pwdScr)?.kind, 'run')

  const screen4 =
    prefix +
    [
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
  assertReadyExact(
    'R3 P1-02 bullet_rule_screen4',
    checkDialogReady('codex', screen4),
    0,
    "Would you like to run the following command?\n$ cat <<'EOF'\n› 1. Example\nQuestions 9/9\nEOF",
    wantApprovalOpts,
  )
  assert.equal(codexAsk(screen4)?.kind, 'run')

  const screenEdit4 =
    prefix +
    [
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
  assertReadyExact(
    'R3 P1-02 bullet_rule_edit4',
    checkDialogReady('codex', screenEdit4),
    0,
    'Would you like to make the following edits?\nDescription: update section\nQuestions 9/9',
    wantApprovalOpts,
  )
  assert.equal(codexAsk(screenEdit4)?.kind, 'edits')

  const screenEditDiff =
    prefix +
    [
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
  assertReadyExact(
    'R3 P1-02 bullet_rule_editDiff',
    checkDialogReady('codex', screenEditDiff),
    0,
    'Would you like to make the following edits?\ndiff --git a/file b/file\nQuestions 9/9',
    wantApprovalOpts,
  )
  assert.equal(codexAsk(screenEditDiff)?.kind, 'edits')
}

// R3 P1-03: Headerless Codex options below "• Previous\n────" must not borrow historical content.
{
  const scr = [
    '• Previous',
    '────────────────────────────────',
    '  › 1. West',
    '    2. East',
    '  tab to add notes | enter to submit answer',
  ].join('\n')
  const rd = checkDialogReady('codex', scr)
  assert.equal(rd.ready, false, 'R3 P1-03 headerless below rule must fail closed')
  assert.equal(rd.reason, 'codex_missing_subject', `R3 P1-03 reason=${rd.reason}`)
  assert.equal(codexAsk(scr), null, 'R3 P1-03 codexAsk must return null')
}

// R3 P1-04: Side-by-side preview truncated before footer vs full fixture.
{
  const full = readFileSync(join(repoRoot, 'testdata', 'screens', 'ask-preview-truncated-opt2.txt'), 'utf8')
  const head8 = full.split('\n').slice(0, 8).join('\n')
  const rdTrunc = checkDialogReady('claude', head8)
  assert.equal(rdTrunc.ready, false, 'R3 P1-04 head -n 8 beside preview must fail closed')
  assert.equal(rdTrunc.reason, 'claude_missing_footer', `R3 P1-04 reason=${rdTrunc.reason}`)

  assertReadyExact(
    'R3 P1-04 full_beside_preview',
    checkDialogReady('claude', full),
    1,
    '←  ☐ Database  ☐ Features  ✔ Submit  →\nWhich database should the service use?',
    [
      { key: '1', label: 'PostgreSQL', rawLabel: 'PostgreSQL', wrappedLabel: 'PostgreSQL' },
      { key: '2', label: 'SQLite', rawLabel: 'SQLite', wrappedLabel: 'SQLite' },
      { key: '3', label: 'Redis', rawLabel: 'Redis', wrappedLabel: 'Redis' },
    ],
  )
}

// R3 P1-05: Heredoc internal rule without inner Bash header & heredoc with "1. First" above inner Bash header.
{
  const heredocNoInnerHead = [
    '─'.repeat(72),
    'Bash command',
    '',
    "  cat <<'EOF'",
    '─'.repeat(72),
    '  echo hello',
    '  EOF',
    '',
    'Do you want to proceed?',
    '❯ 1. Yes',
    '  2. No',
    '',
    'Esc to cancel',
  ].join('\n')
  const heredocWithNum = [
    '─'.repeat(72),
    'Bash command',
    '',
    "  cat <<'EOF'",
    '  1. First',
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
  const yesNo = [
    { key: '1', label: 'Yes', rawLabel: 'Yes', wrappedLabel: 'Yes' },
    { key: '2', label: 'No', rawLabel: 'No', wrappedLabel: 'No' },
  ]
  assertReadyExact(
    'R3 P1-05 heredoc_no_inner_head',
    checkDialogReady('claude', heredocNoInnerHead),
    0,
    "Bash command\ncat <<'EOF'\necho hello\nEOF\nDo you want to proceed?",
    yesNo,
  )
  assert.ok(promptBlock(heredocNoInnerHead)?.promptBody.includes("cat <<'EOF'"))
  assert.equal(
    menuPromptSame(heredocNoInnerHead, heredocNoInnerHead.replace("cat <<'EOF'", "wc -l <<'EOF'"), 'claude'),
    false,
    'R3 P1-05 menuPromptSame(cat, wc) without inner header must be false',
  )

  assertReadyExact(
    'R3 P1-05 heredoc_with_num1',
    checkDialogReady('claude', heredocWithNum),
    0,
    "Bash command\ncat <<'EOF'\n1. First\nBash command\necho hello\nEOF\nDo you want to proceed?",
    yesNo,
  )
  assert.ok(promptBlock(heredocWithNum)?.promptBody.includes("cat <<'EOF'"))
  assert.equal(
    menuPromptSame(heredocWithNum, heredocWithNum.replace("cat <<'EOF'", "wc -l <<'EOF'"), 'claude'),
    false,
    'R3 P1-05 menuPromptSame(cat, wc) with 1. First must be false',
  )
}

// R3 P1-06: Column-0 assistant reply above real switcher & prose containing "❯" must fail closed across all parsers + ownWords.
{
  const replyAboveSwitcher = [
    '────────────────────────────────────────────────────────────',
    '  Ask  Branch   Submit',
    '',
    '  │ Which branch?',
    '',
    '❯ 1. main',
    '  2. release',
    '',
    '  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel',
    '● The branch is main.',
    '  ● main',
    '❯ ◯ writer  2s',
  ].join('\n')
  const proseCursor = [
    '────────────────────────────────────────────────────────────',
    '  Ask  Branch   Submit',
    '',
    '  │ Which branch?',
    '',
    '❯ 1. main',
    '  2. release',
    '',
    '  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel',
    '',
    '● main',
    '● Run this from the ❯ prompt.',
  ].join('\n')
  for (const [label, scr] of [
    ['R3 P1-06 reply_above_switcher', replyAboveSwitcher],
    ['R3 P1-06 prose_cursor_reply', proseCursor],
  ]) {
    assert.equal(checkDialogReady('claude', scr).ready, false, `${label}: checkDialogReady must fail closed`)
    assert.equal(choices(scr, 'claude').length, 0, `${label}: choices must return empty`)
    assert.equal(readAskScreen(scr).kind, 'unknown', `${label}: readAskScreen must return unknown`)
    assert.equal(extractAskRegion(scr), null, `${label}: extractAskRegion must return null`)
  }
}

// R3 P1-08 + P2-02: Scrolled arrows with cursor on option 2 (exact subject & options + readAskScreen + extractAskRegion parity).
{
  const scrolledArrowsOpt2 = [
    '────────────────────────────────────────────',
    '  Ask  Backup   Submit',
    '',
    '  │ Choose backup policy:',
    '',
    '❯ ↑ 2. Keep',
    '↓ 3. Archive',
    '     4. Keep snapshot copies',
    '',
    '  Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const rdOpt2 = checkDialogReady('claude', scrolledArrowsOpt2)
  assertReadyExact(
    'R3 P1-08 scrolled_arrows_opt2',
    rdOpt2,
    0,
    'Ask  Backup   Submit\nChoose backup policy:',
    [
      { key: '2', label: 'Keep', rawLabel: 'Keep', wrappedLabel: 'Keep' },
      { key: '3', label: 'Archive', rawLabel: 'Archive', wrappedLabel: 'Archive' },
    ],
  )
  assert.equal(rdOpt2.choices[1].desc, '4. Keep snapshot copies', 'R3 P1-08 choices[1].desc mismatch')
  const ask = readAskScreen(scrolledArrowsOpt2)
  assert.equal(ask.kind, 'question', `R3 P1-08 readAskScreen failed: ${JSON.stringify(diagnoseAskScreen(scrolledArrowsOpt2))}`)
  assert.equal(ask.options.length, 2, `R3 P1-08 readAskScreen fabricated option 4: ${JSON.stringify(ask.options)}`)
  assert.deepEqual(
    ask.options.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor, desc: o.desc })),
    [
      { n: 2, label: 'Keep', cursor: true, desc: undefined },
      { n: 3, label: 'Archive', cursor: false, desc: '4. Keep snapshot copies' },
    ],
  )
  assert.equal(extractAskRegion(scrolledArrowsOpt2), null, 'R3 P2-02 scrolled_arrows_opt2 extractAskRegion parity with Go AskDialogBounds')
}

// R3 P2-02: Narrow wrapped continuations (screenNum1/screenNum3) extractAskRegion + frame parity.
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
  const screenNum3 = screenNum1.replace('     1. Keep snapshot copies', '     3. Keep snapshot copies')
  for (const [label, scr] of [
    ['screenNum1', screenNum1],
    ['screenNum3', screenNum3],
  ]) {
    const reg = extractAskRegion(scr)
    assert.ok(reg && reg[0] === '  Ask  Backup   Submit' && reg[reg.length - 1].includes('Keep snapshot copies'), `R3 P2-02 ${label} extractAskRegion mismatch: ${JSON.stringify(reg)}`)
  }
}

// R3 P1-09: OpenCode mixed SGR 7 + SGR 44 conflict & bold-only rejection.
{
  const head = '  ┃\n  ┃  \x1b[33m△ Permission required\x1b[0m\n  ┃\n  ┃  $ pwd\n  ┃\n'
  const tail = '\n  ┃                                                  ~/sample-project'
  const mixedRevBg = `${head}  ┃   \x1b[7mAllow once\x1b[0m   \x1b[44mAlways allow\x1b[0m   Reject        ctrl+f fullscreen  ⇆ select  enter confirm${tail}`
  const boldOnly = `${head}  ┃   \x1b[1mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm${tail}`
  assert.equal(checkDialogReady('opencode', mixedRevBg).ready, false, 'R3 P1-09 mixed SGR 7 + SGR 44 must fail closed')
  assert.equal(checkDialogReady('opencode', boldOnly).ready, false, 'R3 P1-09 bold-only must fail closed')
}

// R3 P1-10: 2-line button bar + ~/enter confirm without Permission required header or row hint must fail closed.
{
  const twoLine = '  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject\n  ┃  ~/enter confirm'
  assert.equal(choices(twoLine, 'opencode').length, 0, 'R3 P1-10 2-line ~/enter confirm choices must be empty')
  assert.equal(checkDialogReady('opencode', twoLine).ready, false, 'R3 P1-10 2-line ~/enter confirm checkDialogReady must fail closed')
}

// R3 P1-11: Antigravity truncated second segment & prose rejection, comma & 2-space footer acceptance.
{
  const baseIncomplete = [
    '────────────────',
    ' Run this command?',
    "   cat <<'EOF'",
    '   › 1. Preview only',
    '        7. Detail',
    '     2. Cancel',
  ].join('\n')
  for (const bad of ['  Enter to select · esc to', '  Enter to confirm your name']) {
    assert.equal(choices(`${baseIncomplete}\n${bad}`, 'agy').length, 0, `R3 P1-11 agy must reject ${JSON.stringify(bad)}`)
    assert.equal(checkDialogReady('agy', `${baseIncomplete}\n${bad}`).ready, false, `R3 P1-11 checkDialogReady(agy) must reject ${JSON.stringify(bad)}`)
  }
  const yesNo = [
    { key: '1', label: 'Yes', rawLabel: 'Yes', wrappedLabel: 'Yes' },
    { key: '2', label: 'No', rawLabel: 'No', wrappedLabel: 'No' },
  ]
  for (const good of [' enter confirm, esc cancel', ' enter confirm  esc cancel', ' ↑/↓ Navigate · enter Confirm', ' ↑↓ Navigate · enter Confirm']) {
    const scr = [
      '────────────────────────────────────────────────────────────',
      ' Run this command?',
      '   pwd',
      '',
      ' › 1. Yes',
      '   2. No',
      '',
      good,
    ].join('\n')
    assertReadyExact(`R3 P1-11 agy ${good.trim()}`, checkDialogReady('agy', scr), 0, 'Run this command?\npwd', yesNo)
  }
}

// --- Round 4 Surgical Closure Cases (P1-1, P1-2, P1-3, P3, and 3-way steadyAwk/Go/TS parity) ---

// R4 P1-1: isRuleInsideHeredoc must not break on key-hint-like or question lines inside a heredoc.
{
  for (const [label, hintLines] of [
    ['indented_comma_hint', ['  enter confirm, esc cancel']],
    ['unindented_hint_and_confirm_q', ['enter confirm, esc cancel', 'Do you want to proceed?']],
  ]) {
    const catScr = [
      '────────────────',
      'Bash command',
      "  cat <<'EOF'",
      ...hintLines,
      '────────────────',
      'Bash command',
      '  echo hello',
      '  EOF',
      'Do you want to proceed?',
      '❯ 1. Yes',
      '  2. No',
      'Esc to cancel',
    ].join('\n')
    const wcScr = catScr.replace("cat <<'EOF'", "wc -l <<'EOF'")
    const rd = checkDialogReady('claude', catScr)
    assert.equal(rd.ready, true, `R4 P1-1 ${label}: checkDialogReady must be ready`)
    assert.ok(rd.subject?.includes("cat <<'EOF'"), `R4 P1-1 ${label}: subject truncated: ${JSON.stringify(rd.subject)}`)
    const pb = promptBlock(catScr)
    assert.ok(pb && pb.promptBody.includes("cat <<'EOF'"), `R4 P1-1 ${label}: promptBlock truncated: ${JSON.stringify(pb)}`)
    assert.equal(menuPromptSame(catScr, wcScr, 'claude'), false, `R4 P1-1 ${label}: menuPromptSame(cat, wc) must be false`)
  }
}

// R4 P1-2: Two-space indented "  ↓ 3. Archive" below "❯ ↑ 2. Keep" must not fabricate option 4.
{
  const scr = [
    '────────────────────────────────────────────',
    '  Ask  Backup   Submit',
    '',
    '  │ Choose backup policy:',
    '',
    '❯ ↑ 2. Keep',
    '  ↓ 3. Archive',
    '     4. Keep snapshot copies',
    '',
    '  Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const rd = checkDialogReady('claude', scr)
  assertReadyExact('R4 P1-2 scrolled_arrows_two_space_down', rd, 0, 'Ask  Backup   Submit\nChoose backup policy:', [
    { key: '2', label: 'Keep', rawLabel: 'Keep', wrappedLabel: 'Keep' },
    { key: '3', label: 'Archive', rawLabel: 'Archive', wrappedLabel: 'Archive' },
  ])
  assert.equal(rd.choices[1].desc, '4. Keep snapshot copies', 'R4 P1-2 choices[1].desc mismatch')
  const ask = readAskScreen(scr)
  assert.equal(ask.kind, 'question', `R4 P1-2 readAskScreen failed: ${JSON.stringify(diagnoseAskScreen(scr))}`)
  assert.deepEqual(
    ask.options.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor, desc: o.desc })),
    [
      { n: 2, label: 'Keep', cursor: true, desc: undefined },
      { n: 3, label: 'Archive', cursor: false, desc: '4. Keep snapshot copies' },
    ],
  )
}

// R4 P1-3: OpenCode cross-channel foreground conflicts (SGR 7 + SGR 32, SGR 44 + SGR 32) must fail closed.
{
  const head = '  ┃\n  ┃  \x1b[33m△ Permission required\x1b[0m\n  ┃\n  ┃  $ pwd\n  ┃\n'
  const tail = '\n  ┃                                                  ~/sample-project'
  const revFg = `${head}  ┃   \x1b[7mAllow once\x1b[0m   \x1b[32mAlways allow\x1b[0m   Reject        ⇆ select  enter confirm${tail}`
  const bgFg = `${head}  ┃   \x1b[44mAllow once\x1b[0m   \x1b[32mAlways allow\x1b[0m   Reject        ⇆ select  enter confirm${tail}`
  for (const [label, scr] of [
    ['rev_plus_green_fg', revFg],
    ['blue_bg_plus_green_fg', bgFg],
  ]) {
    assert.equal(choices(scr, 'opencode').length, 0, `R4 P1-3 ${label}: choices must be empty`)
    assert.equal(checkDialogReady('opencode', scr).ready, false, `R4 P1-3 ${label}: checkDialogReady must fail closed`)
  }
}

// R4 P3: Unnumbered cursor-menu footer rejects prose ("Enter to confirm your name").
{
  const agyBoxed = readFileSync(
    join(repoRoot, 'internal', 'convo', 'testdata', 'menu-parity', 'agy-boxed-trust.txt'),
    'utf8',
  )
  const proseBox = agyBoxed.replace('↑/↓ Navigate · enter Confirm', 'Enter to confirm your name')
  assert.equal(choices(proseBox, 'agy').length, 0, 'R4 P3 cursor menu must reject prose footer')
  assert.equal(checkDialogReady('agy', proseBox).ready, false, 'R4 P3 checkDialogReady(agy) must reject prose cursor footer')
}

// R4 P2: 3-way parity across real LC_ALL=C awk (steadyAwk from convo_panel.go), Go AskDialogBounds, and TS extractAskRegion + ownWords.frame.
{
  const panelGo = readFileSync(join(repoRoot, 'internal', 'web', 'convo_panel.go'), 'utf8')
  const m = /const steadyAwk = `([\s\S]*?)`\n\nconst steadyPipe =/.exec(panelGo)
  assert.ok(m, 'could not extract steadyAwk from internal/web/convo_panel.go')
  const steadyAwkSrc = m[1]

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
  const screenNum3 = screenNum1.replace('     1. Keep snapshot copies', '     3. Keep snapshot copies')
  const singleMainReply = [
    '────────────────────────────────────────────────────────────',
    '  Ask  Branch   Submit',
    '',
    '  │ Which branch should we check?',
    '',
    '❯ 1. main',
    '  2. release',
    '  3. Select branch',
    '',
    '  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel',
    '',
    '● main',
  ].join('\n')
  const bgTaskReply = `${singleMainReply}\n  1 background task · ↓ to manage`
  const twoSolidReplies = `${singleMainReply}\n● Done.`
  const realSwitcher = [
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
    '  ● main',
    '❯ ◯ writer  2s',
  ].join('\n')
  const replyAboveSwitcher = [
    '────────────────────────────────────────────────────────────',
    '  Ask  Branch   Submit',
    '',
    '  │ Which branch should we check?',
    '',
    '❯ 1. main',
    '  2. release',
    '',
    '  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel',
    '● The branch is main.',
    '  ● main',
    '❯ ◯ writer  2s',
  ].join('\n')
  const proseCursorReply = [
    '────────────────────────────────────────────────────────────',
    '  Ask  Branch   Submit',
    '',
    '  │ Which branch should we check?',
    '',
    '❯ 1. main',
    '  2. release',
    '',
    '  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel',
    '',
    '● main',
    '● Run this from the ❯ prompt.',
  ].join('\n')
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
  const scrolledArrowsOpt3 = [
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
  const scrolledArrowsOpt2 = [
    '────────────────────────────────────────────',
    '  Ask  Backup   Submit',
    '',
    '  │ Choose backup policy:',
    '',
    '❯ ↑ 2. Keep',
    '↓ 3. Archive',
    '     4. Keep snapshot copies',
    '',
    '  Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const scrolledArrowsOpt2TwoSpace = [
    '────────────────────────────────────────────',
    '  Ask  Backup   Submit',
    '',
    '  │ Choose backup policy:',
    '',
    '❯ ↑ 2. Keep',
    '  ↓ 3. Archive',
    '     4. Keep snapshot copies',
    '',
    '  Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')

  const parityCases = [
    ['narrow_wrapped_num1_before_footer', screenNum1, true],
    ['narrow_wrapped_num3_before_footer', screenNum3, true],
    ['single_bullet_main_reply_after_select_branch', singleMainReply, false],
    ['single_bullet_main_with_bg_task_bar', bgTaskReply, false],
    ['two_solid_assistant_replies', twoSolidReplies, false],
    ['real_two_row_subagent_switcher', realSwitcher, true],
    ['col0_assistant_reply_above_real_switcher', replyAboveSwitcher, false],
    ['prose_cursor_reply_after_bullet_main', proseCursorReply, false],
    ['scrolled_plain_wrapped_continuation', scrolledPlain, false],
    ['scrolled_arrows_opt3_wrapped_continuation', scrolledArrowsOpt3, false],
    ['scrolled_arrows_opt2_wrapped_continuation', scrolledArrowsOpt2, false],
    ['scrolled_arrows_opt2_two_space_down', scrolledArrowsOpt2TwoSpace, false],
  ]

  for (const [name, scr, wantBounded] of parityCases) {
    const awkOut = execFileSync('awk', [steadyAwkSrc], {
      input: `${scr}\n`,
      encoding: 'utf8',
      env: { ...process.env, LC_ALL: 'C' },
    })
    const reg = extractAskRegion(scr)
    if (wantBounded) {
      assert.ok(reg, `3-way parity ${name}: TS extractAskRegion returned null, want bounded`)
      assert.equal(`${reg.join('\n')}\n`, awkOut, `3-way parity ${name}: TS extractAskRegion != steadyAwk output`)
      const f = frame(scr, 1)
      assert.ok(f.startsWith('Ask  '), `3-way parity ${name}: ownWords.frame did not isolate dialog region: ${JSON.stringify(f)}`)
    } else {
      assert.equal(reg, null, `3-way parity ${name}: TS extractAskRegion unexpectedly bounded`)
      assert.ok(awkOut.startsWith('────'), `3-way parity ${name}: steadyAwk unexpectedly bounded instead of full-screen fallback`)
      const f = frame(scr, 1)
      assert.ok(f.startsWith('—'), `3-way parity ${name}: ownWords.frame did not fall back to full screen: ${JSON.stringify(f)}`)
    }
  }
}

console.log('test-screenmatch-phase3: all 10 repros + Round 2/3/4 P1..P3 + 50 golden dialog-scope + 12 3-way awk/Go/TS parity passed')
