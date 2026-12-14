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
const { choices, codexAsk, codexMenu, codexQuestionKey, isNonToolStartupMenu, menuLineLeadIndent, menuPromptSame, refineCodexChoiceLabel, refineCodexChoices, textCols } = await import(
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
    const base = (got[i].rawLabel ?? got[i].label).split('\t')[0]
    const raw = tc.agent === 'codex' ? base.trim() : base.replace(/\s+/g, ' ').trim()
    assert.equal(raw, tc.labels[i], `${tc.name}: option[${i}] rawLabel mismatch`)
    assert.ok(Array.isArray(got[i].keys) && got[i].keys.at(-1) === 'enter', `${tc.name}: option[${i}] must navigate via arrow+enter`)
  }
  // Verify the selected option has keys = ['enter'] (0 arrow steps).
  assert.deepEqual(got[tc.selected].keys, ['enter'], `${tc.name}: selected option ${tc.selected} must map to ['enter']`)
  if (tc.agent === 'codex') {
    const cm = codexMenu(screen)
    assert.equal(cm.scrolled, !!tc.scrolled, `${tc.name}: codexMenu.scrolled mismatch`)
  }
  if (tc.prompt_differs_from) {
    const other = readFileSync(join(parityDir, tc.prompt_differs_from), 'utf8')
    assert.equal(
      menuPromptSame(screen, other, tc.agent, 80, 80),
      false,
      `${tc.name}: TS menuPromptSame(${tc.file}, ${tc.prompt_differs_from}) must be false`,
    )
  }
}

// Verify Codex cross-width prompt identity, wrapped 40-col codexAsk, commandClipped, and log refinement.
{
  const wideCJK = readFileSync(join(parityDir, '../codex-width/0.177.4-142x40-exec-cjk-visible.txt'), 'utf8')
  const narrowCJK = readFileSync(join(parityDir, '../codex-width/0.177.4-40x40-exec-cjk-visible.txt'), 'utf8')
  const narrowPath = readFileSync(join(parityDir, '../codex-width/0.177.4-40x40-exec-long-path-visible.txt'), 'utf8')
  const veryLong40 = readFileSync(join(parityDir, '../codex-width/0.177.4-40x40-exec-very-long-visible.txt'), 'utf8')
  assert.equal(menuPromptSame(wideCJK, narrowCJK, 'codex', 142, 40), true, 'TS menuPromptSame must match same Codex prompt across widths (142 vs 40)')
  assert.equal(menuPromptSame(wideCJK, narrowCJK, 'codex', 0, 0), false, 'TS menuPromptSame must fail closed when widths are unknown (0)')
  assert.equal(menuPromptSame(wideCJK, narrowPath, 'codex', 142, 40), false, 'TS menuPromptSame must reject different Codex commands')
  const cx40 = codexAsk(narrowCJK, 40)
  assert.ok(cx40 && cx40.kind === 'run', 'codexAsk must parse 40-col wrapped Would you like to run header')
  assert.equal(cx40.question, 'Would you like to run the following command?')

  // 22-col real Codex 0.177 fixture: 3-line wrapped header, CJK Reason, and mid-path hard wraps.
  const narrow53 = readFileSync(join(parityDir, '../codex-narrow-53.txt'), 'utf8')
  const narrow22 = readFileSync(join(parityDir, '../codex-narrow-22.txt'), 'utf8')
  assert.equal(menuPromptSame(narrow53, narrow22, 'codex', 53, 22), true, 'TS menuPromptSame must match 53-col and 22-col Codex approval screens')
  assert.equal(menuPromptSame(narrow22, narrow53, 'codex', 22, 53), true, 'TS menuPromptSame must be symmetric for 22-col and 53-col Codex screens')
  assert.equal(menuPromptSame(narrow53, narrow22, 'codex', 0, 22), false, 'TS menuPromptSame must fail closed when initCols is 0')
  assert.equal(menuPromptSame(narrow53, narrow22, 'codex', 53, 0), false, 'TS menuPromptSame must fail closed when liveCols is 0')
  const cx22 = codexAsk(narrow22, 22)
  assert.ok(cx22 && cx22.kind === 'run', 'codexAsk must parse 3-line wrapped header at 22 cols')
  assert.equal(cx22.question, 'Would you like to run the following command?')
  // Also works when cols is omitted (display-only classification).
  const cx22NoCols = codexAsk(narrow22)
  assert.ok(cx22NoCols && cx22NoCols.kind === 'run', 'codexAsk without explicit cols must still parse 22-col wrapped header')
  const cxLong = codexAsk(veryLong40)
  assert.ok(cxLong && cxLong.kind === 'run' && cxLong.scrolled && cxLong.commandClipped, 'codexAsk must mark elided 40x40 very-long as scrolled + commandClipped')
  assert.equal(
    refineCodexChoiceLabel(
      "Yes, and don't ask again for commands that start with `mkdir -p /home/alice/ backup` (p)",
      'mkdir -p /home/alice/backup && cp .env /home/alice/backup/env.bak',
      "Yes, and don't ask again for commands that start with `mkdir -p /home/alice/\nbackup` (p)",
    ),
    "Yes, and don't ask again for commands that start with `mkdir -p /home/alice/backup` (p)",
  )
  assert.equal(
    refineCodexChoiceLabel(
      "Yes, and don't ask again for commands that start with `touch /home/alice/ proj…",
      'touch /home/alice/projects/file.txt',
      "Yes, and don't ask again for commands that start with `touch /home/alice/\nproj…",
    ),
    "Yes, and don't ask again for commands that start with `touch /home/alice/proj…",
  )

  // Review 2 regression checks (Findings 2, 3, 4, 6, 8, 9):
  const mkCodex = (body, opt1, opt2) =>
    `${body}\n› 1. ${opt1}\n  2. ${opt2}\n  Press enter to confirm or esc to cancel`
  const cmdHead = '  Would you like to run the following command?\n\n  Environment: local\n\n  $ '

  // Finding 2: heredoc containing "write file report" must not be mistaken for header.
  assert.equal(
    menuPromptSame(
      mkCodex(`${cmdHead}cat <<'EOF'\n  content A\n  write file report\n  EOF`, 'Yes, proceed (y)', 'No, and tell Codex what to do differently (esc)'),
      mkCodex(`${cmdHead}cat <<'EOF'\n  content B\n  write file report\n  EOF`, 'Yes, proceed (y)', 'No, and tell Codex what to do differently (esc)'),
      'codex',
    ),
    false,
    'TS menuPromptSame must not mistake command body line for Codex header',
  )

  // Finding 3: alpha\nbeta vs alpha  beta and swapped "release candidate" vs "releasecandidate".
  assert.equal(
    menuPromptSame(
      mkCodex(`${cmdHead}python3 - <<'PY'\n  print('''alpha\n  beta''')\n  PY`, 'Yes, proceed (y)', 'No, and tell Codex what to do differently (esc)'),
      mkCodex(`${cmdHead}python3 - <<'PY'\n  print('''alpha  beta''')\n  PY`, 'Yes, proceed (y)', 'No, and tell Codex what to do differently (esc)'),
      'codex',
    ),
    false,
    'TS menuPromptSame must distinguish alpha\\nbeta from alpha  beta',
  )
  const qA = ['Questions 1/1', 'Which directory?', '› 1. release candidate', '  2. releasecandidate', '  3. None of the above', '  tab to add notes | enter to submit answer'].join('\n')
  const qB = ['Questions 1/1', 'Which directory?', '› 1. releasecandidate', '  2. release candidate', '  3. None of the above', '  tab to add notes | enter to submit answer'].join('\n')
  assert.equal(menuPromptSame(qA, qB, 'codex'), false, 'TS menuPromptSame must distinguish swapped whitespace options')
  assert.notEqual(codexQuestionKey(qA), codexQuestionKey(qB), 'TS codexQuestionKey must distinguish swapped whitespace options')

  // Finding 4: lagging log must not rewrite single-line spacing or rawLabel, and tabs at wrap points are rejected.
  const fullShort = readFileSync(join(parityDir, '../codex-width/0.177.4-142x40-exec-short-visible.txt'), 'utf8')
  const shortOpts = choices(fullShort, 'codex')
  for (const staleCmd of ['touch out .txt', 'touch\tout.txt']) {
    const refined = refineCodexChoices(shortOpts, staleCmd)
    assert.equal(refined[1].label, shortOpts[1].label, `stale cmd ${JSON.stringify(staleCmd)} must not rewrite single-line label`)
    assert.equal(refined[1].rawLabel, shortOpts[1].rawLabel, `stale cmd ${JSON.stringify(staleCmd)} must not rewrite rawLabel`)
  }
  const wrappedOpt = [
    {
      key: '2',
      label: "Yes, and don't ask again for commands that start with `curl https://example.com/aaa bbb` (p)",
      rawLabel: "Yes, and don't ask again for commands that start with `curl https://example.com/aaa bbb` (p)",
      wrappedLabel: "Yes, and don't ask again for commands that start with `curl https://example.com/aaa\nbbb` (p)",
      keys: ['down', 'enter'],
    },
  ]
  const refinedWrap = refineCodexChoices(wrappedOpt, 'curl https://example.com/aaabbb')
  assert.equal(
    refinedWrap[0].label,
    "Yes, and don't ask again for commands that start with `curl https://example.com/aaabbb` (p)",
    'refineCodexChoices updates display label at wrap point',
  )
  assert.equal(
    refinedWrap[0].rawLabel,
    wrappedOpt[0].rawLabel,
    'refineCodexChoices must keep rawLabel as the screen-derived submission target',
  )

  // Finding 6: partial Codex menu marks only truncated options as truncated.
  const justify60 = readFileSync(join(parityDir, '../codex-width/0.177.4-60x14-exec-justify-visible.txt'), 'utf8')
  const justify60Menu = codexMenu(justify60)
  assert.equal(justify60Menu.scrolled, true, '60x14-exec-justify must be partial/scrolled')
  assert.equal(!!justify60Menu.out[1].truncated, false, '60x14-exec-justify opt2 is completely visible and not truncated')
  const short40 = readFileSync(join(parityDir, '../codex-width/0.177.4-40x14-exec-short-visible.txt'), 'utf8')
  const short40Menu = codexMenu(short40)
  assert.equal(short40Menu.scrolled, true, '40x14-exec-short must be partial/scrolled')
  assert.equal(!!short40Menu.out[1].truncated, true, '40x14-exec-short opt2 is cut and must be marked truncated')

  // Finding 8: ZWJ emoji width parity.
  assert.equal(textCols('👩‍💻👩‍💻👩‍💻👩‍💻👩‍💻 abcdefghij'), 21, 'textCols(5x ZWJ + ascii) must be 21')
  assert.equal(textCols('👨‍👩‍👧‍👦👍🏽☀️🇨🇳'), 8, 'textCols(emoji clusters) must be 8')

  // Review 3 regression checks (Findings 4, 5, 6):
  // Finding 4: codexQuestionKey must not collapse internal spaces ("release candidate" vs "release  candidate").
  const qSpaceA = ['Questions 1/1', 'Which release?', '› 1. release candidate', '  2. release  candidate', '  tab to add notes | enter to submit answer'].join('\n')
  const qSpaceB = ['Questions 1/1', 'Which release?', '  1. release  candidate', '› 2. release candidate', '  tab to add notes | enter to submit answer'].join('\n')
  assert.notEqual(
    codexQuestionKey(qSpaceA),
    codexQuestionKey(qSpaceB),
    'TS codexQuestionKey must distinguish single-space vs double-space options',
  )

  // Review 4 regression 1: codexQuestionKey must stay stable when the same
  // question rewraps (e.g. "Archive to the staging directory" wrapping onto a
  // second line), while still keeping non-wrap double spaces distinct.
  const qWrapWide = [
    'Questions 1/1',
    'Which destination?',
    '› 1. Archive to the staging directory',
    '  2. None of the above',
    '  tab to add notes | enter to submit answer',
  ].join('\n')
  const qWrapNarrow = [
    'Questions 1/1',
    'Which destination?',
    '  1. Archive to the staging',
    '     directory',
    '› 2. None of the above',
    '  tab to add notes | enter to submit answer',
  ].join('\n')
  assert.equal(
    codexQuestionKey(qWrapWide),
    codexQuestionKey(qWrapNarrow),
    'TS codexQuestionKey must remain equal when the same option label rewraps across lines',
  )
  const qWrapDblWide = [
    'Questions 1/1',
    'Which destination?',
    '› 1. Archive  to the staging directory',
    '  2. None of the above',
    '  tab to add notes | enter to submit answer',
  ].join('\n')
  const qWrapDblNarrow = [
    'Questions 1/1',
    'Which destination?',
    '  1. Archive  to the staging',
    '     directory',
    '› 2. None of the above',
    '  tab to add notes | enter to submit answer',
  ].join('\n')
  assert.equal(
    codexQuestionKey(qWrapDblWide),
    codexQuestionKey(qWrapDblNarrow),
    'TS codexQuestionKey must match across rewrap while preserving in-line double space',
  )
  assert.notEqual(
    codexQuestionKey(qWrapNarrow),
    codexQuestionKey(qWrapDblNarrow),
    'TS codexQuestionKey must still distinguish non-wrap double space when wrapped elsewhere',
  )

  // Finding 5: heredoc blank lines and leading indentation inside command body.
  const hdNoBlank = mkCodex(`${cmdHead}cat <<'EOF'\n  alpha\n  beta\n  EOF`, 'Yes, proceed (y)', 'No, and tell Codex what to do differently (esc)')
  const hdBlank = mkCodex(`${cmdHead}cat <<'EOF'\n  alpha\n\n  beta\n  EOF`, 'Yes, proceed (y)', 'No, and tell Codex what to do differently (esc)')
  const hdIndent2 = mkCodex(`${cmdHead}cat <<'EOF'\n  alpha\n    beta\n  EOF`, 'Yes, proceed (y)', 'No, and tell Codex what to do differently (esc)')
  const hdIndent1 = mkCodex(`${cmdHead}cat <<'EOF'\n  alpha\n   beta\n  EOF`, 'Yes, proceed (y)', 'No, and tell Codex what to do differently (esc)')
  const hdFixture = readFileSync(join(parityDir, 'codex-heredoc-blank-indent.txt'), 'utf8')
  const hdWrappedSame =
    "  Would you like to run the following\n  command?\n\n  Environment: local\n\n  $ cat <<'EOF'\n  alpha\n\n    beta\n  EOF\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do\n     differently (esc)\n\n  Press enter to confirm or esc to\n  cancel"
  assert.equal(menuPromptSame(hdBlank, hdNoBlank, 'codex', 80, 80), false, 'TS menuPromptSame must distinguish heredoc blank line')
  assert.equal(menuPromptSame(hdIndent2, hdNoBlank, 'codex', 80, 80), false, 'TS menuPromptSame must distinguish 2-space heredoc indentation')
  assert.equal(menuPromptSame(hdIndent1, hdNoBlank, 'codex', 80, 80), false, 'TS menuPromptSame must distinguish 1-space heredoc indentation')
  assert.equal(menuPromptSame(hdFixture, hdNoBlank, 'codex', 80, 80), false, 'TS menuPromptSame must distinguish shared blank+indent fixture')
  assert.equal(menuPromptSame(hdFixture, hdWrappedSame, 'codex', 80, 40), true, 'TS menuPromptSame must match same blank+indent heredoc across wrap')

  // Finding 6: literal double spaces inside backtick prefix must be preserved in display and rawLabel.
  const dblSpaceScreen = readFileSync(join(parityDir, 'codex-backtick-double-space.txt'), 'utf8')
  const dblSpaceOpts = choices(dblSpaceScreen, 'codex')
  const wantDblLabel = "Yes, and don't ask again for commands that start with `printf '%s' 'a  b'` (p)"
  assert.equal(dblSpaceOpts[1].label, wantDblLabel, 'TS choices must preserve double space inside backtick prefix')
  assert.equal(dblSpaceOpts[1].rawLabel, wantDblLabel, 'TS choices rawLabel must preserve double space inside backtick prefix')
  const dblRefined = refineCodexChoices(dblSpaceOpts, "printf '%s' 'a  b'")
  assert.equal(dblRefined[1].label, wantDblLabel, 'TS refineCodexChoices must keep double space inside backtick prefix')

  // Round-2 Finding 7: comment in cmd must not hijack a wrapped "commands that start with" rule.
  const commentCmd = 'touch /tmp/file-"name" # touch /tmp/file- name'
  const commentScreen = [
    '  Would you like to run the following command?',
    '',
    '  Environment: local',
    '',
    `  $ ${commentCmd}`,
    '',
    '› 1. Yes, proceed (y)',
    "  2. Yes, and don't ask again for commands",
    '     that start with `touch /tmp/file-',
    '     name` (p)',
    '  3. No, and tell Codex what to do differently (esc)',
    '',
    '  Press enter to confirm or esc to cancel',
  ].join('\n')
  const commentOpts = choices(commentScreen, 'codex')
  const wantCommentOpt2 = "Yes, and don't ask again for commands that start with `touch /tmp/file-name` (p)"
  assert.equal(commentOpts[1].label, wantCommentOpt2, 'TS choices must resolve screen rule touch /tmp/file-name')
  assert.equal(commentOpts[1].rawLabel, wantCommentOpt2, 'TS choices rawLabel must resolve screen rule touch /tmp/file-name')
  const commentRefined = refineCodexChoices(commentOpts, commentCmd)
  assert.equal(commentRefined[1].label, wantCommentOpt2, 'TS refineCodexChoices must not match inside # comment')

  // Round-2 review findings #1, #4, #5: hard safety rule & Go/TS indent parity.
  // 1. Antigravity body ending with 3-line "Would you like to / run / this check again?"
  const mkAgyTail = (withHead, op) =>
    [
      ...(withHead ? ['Allow execution?'] : []),
      op,
      'Would you like to',
      'run',
      'this check again?',
      '',
      '› 1. Allow once',
      '  2. Deny',
      '',
      '1-2 to select · Esc to cancel',
    ].join('\n')
  assert.equal(
    menuPromptSame(mkAgyTail(true, 'run first operation'), mkAgyTail(true, 'run second operation'), 'agy'),
    false,
    'TS menuPromptSame must reject agy prompts with 3-line Would you like to / run / this check again? tail (with header)',
  )
  assert.equal(
    menuPromptSame(mkAgyTail(false, 'run first operation'), mkAgyTail(false, 'run second operation'), 'agy'),
    false,
    'TS menuPromptSame must reject agy prompts with 3-line Would you like to / run / this check again? tail (no header)',
  )

  // 2. Antigravity body with trailing "Bash / command" below real header: earliest candidate wins.
  const mkAgyBash = (op) =>
    ['Allow execution?', op, 'Bash', 'command', '', '› 1. Allow once', '  2. Deny', '', '1-2 to select · Esc to cancel'].join('\n')
  assert.equal(
    menuPromptSame(mkAgyBash('run first operation'), mkAgyBash('run second operation'), 'agy'),
    false,
    'TS menuPromptSame must pick earliest header candidate when body contains Bash / command',
  )

  // 3. Codex clipped "Folder access" with differing paths above 3-line "Trust / this / folder?"
  const mkCodexClippedTrust = (dir) =>
    [
      `  ${dir}`,
      '',
      '  Trust',
      '  this',
      '  folder?',
      '  Codex can read files here.',
      '',
      '› 1. Yes, trust this folder',
      '  2. No, exit',
      '',
      '  Press enter to confirm or esc to go back',
    ].join('\n')
  assert.equal(
    menuPromptSame(mkCodexClippedTrust('/one/project'), mkCodexClippedTrust('/two/project'), 'codex'),
    false,
    'TS menuPromptSame must reject clipped Codex Folder access with differing paths above Trust / this / folder?',
  )

  // 4. Go/TS leading indentation parity (Tab = 2, full-width space U+3000 = 2, box borders stripped).
  const indentCases = [
    ['plain', 0],
    [' one', 1],
    ['  two', 2],
    ['\ttab', 2],
    [' \tspace_tab', 3],
    ['\u3000fullwidth', 2],
    ['│\ttab_boxed│', 2],
    ['│ one_boxed │', 1],
    ['│  two_boxed│', 2],
  ]
  for (const [line, want] of indentCases) {
    assert.equal(menuLineLeadIndent(line), want, `TS menuLineLeadIndent(${JSON.stringify(line)}) must equal ${want}`)
  }
  const mkTabAgy = (body, lead, wrapped) =>
    [
      '△ Permission required',
      `   ${body}`,
      ...(wrapped ? [`${lead}Would you like to`, '  proceed?'] : [`${lead}Would you like to proceed?`]),
      '',
      '› 1. Allow once',
      '  2. Deny',
      '',
      '1-2 to select · Esc to cancel',
    ].join('\n')
  assert.equal(
    menuPromptSame(mkTabAgy('different body A', '\t', true), mkTabAgy('different body B', '\t', false), 'agy'),
    false,
    'TS menuPromptSame must treat leading Tab as indent >= 2 and reject differing body above it',
  )
  assert.equal(
    menuPromptSame(mkTabAgy('different body A', '\u3000', true), mkTabAgy('different body B', '\u3000', false), 'agy'),
    false,
    'TS menuPromptSame must treat leading full-width space as indent >= 2 and reject differing body above it',
  )
  const mkTabNoOuter = (body, lead) =>
    [body, `${lead}Would you like to`, '  proceed?', '', '› 1. Allow once', '  2. Deny', '', '1-2 to select · Esc to cancel'].join('\n')
  assert.equal(
    menuPromptSame(mkTabNoOuter('op A', '\t'), mkTabNoOuter('op B', '\t'), 'agy'),
    false,
    'TS menuPromptSame must not anchor on Tab-indented pseudo-header even without outer header',
  )

  // 5. Codex scrollback pseudo-header above real command approval:
  // menuPromptSame fails safe (false), while codexAsk display classification still identifies kind='run'.
  const ask53 = narrow53.slice(narrow53.indexOf('  Would you like to'))
  const scrollbackFakeEdits = [
    '  Would you like to',
    '  make the following',
    '  edits?',
    '  Description: earlier scrollback output',
    '',
    '',
  ].join('\n')
  assert.equal(
    menuPromptSame(scrollbackFakeEdits + ask53, ask53, 'codex'),
    false,
    'TS menuPromptSame must fail safe when scrollback contains a pseudo-header without a turn boundary',
  )
  const cxWithScrollback = codexAsk(scrollbackFakeEdits + ask53)
  assert.ok(
    cxWithScrollback && cxWithScrollback.kind === 'run',
    `codexAsk must classify real command approval as kind=run despite scrollback edits pseudo-header, got ${JSON.stringify(cxWithScrollback)}`,
  )
  // Heredoc-embedded fake edits header inside a real command approval must STILL classify as kind='run'.
  const heredocFakeEdits = mkCodex(
    `${cmdHead}cat <<'EOF'\n  Would you like to make the following edits?\n  Description: inside heredoc\n  EOF`,
    'Yes, proceed (y)',
    'No, and tell Codex what to do differently (esc)',
  )
  const cxHeredoc = codexAsk(heredocFakeEdits)
  assert.ok(
    cxHeredoc && cxHeredoc.kind === 'run',
    `codexAsk must keep outer kind=run when heredoc body contains fake edits header, got ${JSON.stringify(cxHeredoc)}`,
  )

  // Round-3 New Issue #4: standalone "Update available" inside a command approval
  // body (Reason: Check requested. / Update available / $ printf OK) must NOT
  // misclassify as kind='update' or isNonToolStartupMenu() === true.
  const cmdWithUpdateLine = [
    '  Would you like to run the following command?',
    '',
    '  Reason: Check requested.',
    '  Update available',
    '  $ printf OK',
    '',
    '› 1. Yes, proceed (y)',
    '  2. No, and tell Codex what to do differently (esc)',
    '',
    '  Press enter to confirm or esc to go back',
  ].join('\n')
  const cxCmdWithUpdate = codexAsk(cmdWithUpdateLine)
  assert.ok(
    cxCmdWithUpdate && cxCmdWithUpdate.kind === 'run',
    `codexAsk must classify command approval containing "Update available" as kind=run, got ${JSON.stringify(cxCmdWithUpdate)}`,
  )
  assert.equal(
    isNonToolStartupMenu(cmdWithUpdateLine, 'codex'),
    false,
    'isNonToolStartupMenu must return false for command approval containing "Update available"',
  )

  // Real Devin wide (80) vs narrow (44) positive + negative check in TS parity.
  const devinWide = readFileSync(join(parityDir, '../devin-screens/04-approve-exec.txt'), 'utf8')
  const devinNarrow = readFileSync(join(parityDir, '../devin-screens/04b-approve-exec-narrow.txt'), 'utf8')
  assert.equal(menuPromptSame(devinWide, devinNarrow, 'devin', 80, 44), true, 'TS menuPromptSame must match Devin wide (80) vs narrow (44)')
  assert.equal(menuPromptSame(devinWide, devinNarrow, 'devin', 0, 0), false, 'TS menuPromptSame must fail closed for Devin when cols=0')

  // Round-3: ALL 8 exact negative snapshot pairs from .brief/leftover-review2.txt
  // MUST return false across 80-col, 22-col, and unknown (0-col) comparisons.
  const revAgy = (body) =>
    [...body, '', '› 1. Allow once', '  2. Deny', '', '1-2 to select · Esc to cancel'].join('\n')
  const revCodex = (body) =>
    [
      ...body,
      '',
      '› 1. Yes, proceed (y)',
      '  2. No, and tell Codex what to do differently (esc)',
      '',
      '  Press enter to confirm or esc to go back',
    ].join('\n')
  const revHeading = ['  Would you like to run the following command?', '']
  const revDevin = (body) =>
    [
      ' ● Running command',
      ...body,
      '',
      '❭ Allow  Write(~/projects/demo)',
      '  Accept edits mode',
      '  Bypass mode',
      '  Deny',
      '',
      '↑↓ select · e edit · ↵ confirm · esc cancel',
    ].join('\n')
  const revOpenCode = (body) =>
    [
      '  ┃',
      '  ┃  \x1b[33m△ Permission required\x1b[0m',
      '  ┃',
      ...body,
      '  ┃',
      '  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm',
      '  ┃                                                  ~/proj',
    ].join('\n')
  const revClaude = (body) =>
    [
      '──────────────────────────────────────────────',
      ' Bash command',
      '',
      ...body,
      '   Sample command',
      '',
      ' Do you want to proceed?',
      ' ❯ 1. Yes',
      '   2. No',
      '',
      ' Esc to cancel · Tab to amend · ctrl+e to explain',
    ].join('\n')

  const review2ExactNegatives = [
    [
      'Agy 1',
      'agy',
      revAgy(['Allow execution?', "$ cat <<'EOF'", 'Would you li', 'ke to run the following command?', 'EOF']),
      revAgy(['Allow execution?', "$ cat <<'EOF'", 'Would you like to run the following command?', 'EOF']),
    ],
    [
      'Agy 2',
      'agy',
      revAgy(['run ALPHA', 'Would you like to', 'run the following', 'command?']),
      revAgy(['run BRAVO', 'Would you like to', 'run the following', 'command?']),
    ],
    [
      'Codex 1',
      'codex',
      revCodex(['  ALPHA', '  Update available', '  $ printf OK']),
      revCodex(['  BRAVO', '  Update available', '  $ printf OK']),
    ],
    [
      'Codex 2',
      'codex',
      revCodex([...revHeading, "  $ cat <<'EOF'", '  ────────', '  EOF']),
      revCodex([...revHeading, "  $ cat <<'EOF'", '  ━━━━━━━━', '  EOF']),
    ],
    [
      'Codex 3',
      'codex',
      revCodex([...revHeading, "  $ printf '%s' 'red", "  blue'"]),
      revCodex([...revHeading, "  $ printf '%s' 'redblue'"]),
    ],
    ['Devin', 'devin', revDevin([" │ $ printf '%s' 'red", " └   blue'"]), revDevin([" └ $ printf '%s' 'redblue'"])],
    [
      'OpenCode',
      'opencode',
      revOpenCode(["  ┃  $ printf '%s' 'red", "  ┃  blue'"]),
      revOpenCode(["  ┃  $ printf '%s' 'redblue'"]),
    ],
    ['Claude', 'claude', revClaude(["   printf '%s' 'red", "   blue'"]), revClaude(["   printf '%s' 'redblue'"])],
  ]
  for (const [label, agent, snapA, snapB] of review2ExactNegatives) {
    for (const cols of [80, 22, 0]) {
      assert.equal(
        menuPromptSame(snapA, snapB, agent, cols, cols),
        false,
        `TS review2 exact negative [${label}] cols=${cols} (A vs B) must be false`,
      )
      assert.equal(
        menuPromptSame(snapB, snapA, agent, cols, cols),
        false,
        `TS review2 exact negative [${label}] cols=${cols} (B vs A) must be false`,
      )
    }
  }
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
assert.doesNotMatch(replySrc, /refineCodexChoices/, 'ReplyDialog/InlineReply must display the exact screen-derived rule that Go verifies and submits')
assert.match(replySrc, /\|\| !!o\.truncated/, 'ReplyDialog/InlineReply must disable truncated option buttons')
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
