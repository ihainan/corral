import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import React from 'react'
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
const agySlashUrl = transpileDataUrl('web/src/terminal/agySlash.ts')

const { asksQuestion, checkDialogReady, choices, escActionOf, menuPromptSame, promptBlock, promptRegion, question } = await import(menuUrl)
const {
  classifyAgySlashCommand,
  extractAgySecurityWarning,
  isAgyIntermediateReply,
  isAgyWriteInOpen,
} = await import(agySlashUrl)

function wrapSoft(text, width) {
  const words = text.trim().split(/\s+/)
  const out = []
  let cur = words[0] ?? ''
  for (let i = 1; i < words.length; i++) {
    if (cur.length + 1 + words[i].length <= width) {
      cur += ' ' + words[i]
    } else {
      out.push(cur)
      cur = words[i]
    }
  }
  if (cur) out.push(cur)
  return out
}

function wrapHard(text, width) {
  const chars = [...text]
  const out = []
  for (let i = 0; i < chars.length; i += width) {
    out.push(chars.slice(i, i + width).join(''))
  }
  return out
}

const widths = [36, 37, 38, 39, 40, 41, 42, 43, 44, 45, 46, 47, 48, 60, 80, 120]

// 1. All 10 ToolConfirmationModel headers across 36-48, 60, 80, 120 cols (soft & hard wrap)
{
  const cases = [
    { header: 'Run this command?', body: '  echo ok', footer: 'Enter confirm · Tab amend · Esc cancel', esc: 'cancel' },
    {
      header: 'Allow sandbox bypass for command execution?',
      body: '  curl https://example.org',
      footer: 'Enter confirm · Esc cancel',
      esc: 'cancel',
    },
    { header: 'Allow administrator elevation?', body: '  systemctl status app', footer: 'Enter confirm · Esc cancel', esc: 'cancel' },
    {
      header: 'Accept this file edit?',
      body: '  Edit: /workspace/demo/main.go',
      footer: 'Esc disabled during file edits — press 1 to accept or 2 to reject.',
      esc: 'none',
    },
    { header: 'Allow creation of this file?', body: '  New file: /workspace/demo/new.ts', footer: 'Enter confirm · Esc cancel', esc: 'cancel' },
    { header: 'Allow access to this file?', body: '  File: /workspace/demo/.env', footer: 'Enter confirm · Esc cancel', esc: 'cancel' },
    { header: 'Allow external directory access?', body: '  Path: /workspace/shared', footer: 'Enter confirm · Esc cancel', esc: 'cancel' },
    { header: 'Allow access to this URL?', body: '  https://docs.example.org/v2', footer: 'Enter confirm · Esc cancel', esc: 'cancel' },
    { header: 'Allow calling this tool?', body: '  Tool: search_pages', footer: 'Enter confirm · Esc cancel', esc: 'cancel' },
    { header: 'Allow remote debugging?', body: '  http://127.0.0.1:9222/json', footer: 'Enter confirm · Esc cancel', esc: 'cancel' },
  ]

  for (const tc of cases) {
    for (const mode of ['soft', 'hard']) {
      const wrap = mode === 'soft' ? wrapSoft : wrapHard
      for (const w of widths) {
        const scr = [
          '─'.repeat(Math.min(w, 60)),
          tc.body,
          ...wrap(tc.header, w),
          '',
          '› 1. Yes, allow once',
          '  2. No, deny',
          '',
          ...wrap(tc.footer, w),
        ].join('\n')

        const opts = choices(scr, 'agy')
        assert.equal(opts.length, 2, `${tc.header} (${mode} ${w}col): choices len=${opts.length}`)
        const rd = checkDialogReady('agy', scr)
        assert.equal(rd.ready, true, `${tc.header} (${mode} ${w}col): checkDialogReady failed: ${JSON.stringify(rd)}`)
        const q = question(scr)
        assert.equal(q, tc.header, `${tc.header} (${mode} ${w}col): question=${JSON.stringify(q)}`)
        const pb = promptBlock(scr)
        assert.ok(pb, `${tc.header} (${mode} ${w}col): promptBlock returned null`)
        assert.equal(pb.head, tc.header, `${tc.header} (${mode} ${w}col): promptBlock.head=${JSON.stringify(pb.head)}`)
        assert.equal(pb.question, tc.header, `${tc.header} (${mode} ${w}col): promptBlock.question=${JSON.stringify(pb.question)}`)
        assert.ok(pb.lines.length >= 1, `${tc.header} (${mode} ${w}col): promptBlock.lines empty`)
        assert.equal(escActionOf(scr, 'agy'), tc.esc, `${tc.header} (${mode} ${w}col): escActionOf mismatch`)
      }
    }
  }
}

// 2. question() uppercase continuation ("URL?"), escActionOf("Esc Later" -> "later"), and non-greedy file-edit footer
{
  const upperWrap = [
    '────────────────────────────────────',
    '  https://docs.example.org/spec',
    'Allow access to this',
    'URL?',
    '› 1. Allow once',
    '  2. Deny',
    'Enter confirm · Esc cancel',
  ].join('\n')
  assert.equal(question(upperWrap), 'Allow access to this URL?')

  const escLaterScr = [
    'Question 1/2: Choose environment?',
    '› 1. Staging',
    '  2. Production',
    'Enter Select · Esc Later',
  ].join('\n')
  assert.equal(escActionOf(escLaterScr, 'agy'), 'later', 'Esc Later must return later instead of reject')
  assert.equal(checkDialogReady('agy', escLaterScr).ready, true)

  // P2-2 regression: historical file-edit approval in scrollback MUST NOT
  // override a current bottom Question dialog's "Esc Later" action with "none".
  const histFileEditThenEscLater = [
    '────────────────────────────────────────────',
    '  Edit: /workspace/demo/old.go',
    'Accept this file edit?',
    '› 1. Accept',
    '  2. Reject',
    'Esc disabled during file edits — press 1 to accept or 2 to reject.',
    '● Edit applied.',
    '────────────────────────────────────────────',
    'Question 1/2: Choose environment?',
    '› 1. Staging',
    '  2. Production',
    'Enter Select · Esc Later',
  ].join('\n')
  assert.equal(
    escActionOf(histFileEditThenEscLater, 'agy'),
    'later',
    'historical scrollback Accept this file edit? must not suppress current Esc Later',
  )
  assert.equal(
    escActionOf(histFileEditThenEscLater),
    'later',
    'historical scrollback Accept this file edit? must not suppress current Esc Later even without explicit agent arg',
  )

  const greedyProseScr = [
    'Accept this file edit?',
    '› 1. Accept',
    '  2. Reject',
    'Esc disabled during file edits —',
    'random prose injected in between',
    'press 1 to accept or 2 to reject.',
  ].join('\n')
  assert.equal(checkDialogReady('agy', greedyProseScr).ready, false, 'file-edit footer must not greedily swallow prose')
}

// 3. checkDialogReady('agy') & menuPromptSame(..., 'agy'):
//    ActiveItemsModel stripping, ExpandedView/Amend/SubagentDetailModel rejection,
//    and preview-above-header differentiation in menuPromptSame.
{
  const makeRunScreen = (cmd, timer) =>
    [
      '────────────────────────────────────────────',
      `  ${cmd}`,
      'Run this command?',
      '› 1. Yes, allow once',
      '  2. No, deny',
      'Enter confirm · Tab amend · Esc cancel',
      '────────────────────────────────────────────',
      `● [${timer}] Worker 1 running`,
      '  ↑ 2 more',
      '  1 subagent',
      '── 45% · 90k/200k ctx ──',
      '  accept edits · Gemini Carbon · AI Credits: 91%',
      '  · high · /agents',
    ].join('\n')

  const scrCmdA1 = makeRunScreen('rm -rf /workspace/demo/alpha', '00:12')
  const scrCmdA2 = makeRunScreen('rm -rf /workspace/demo/alpha', '01:05')
  const scrCmdB = makeRunScreen('rm -rf /workspace/demo/beta', '00:12')

  assert.equal(checkDialogReady('agy', scrCmdA1).ready, true, 'ActiveItemsModel with subagents/AI Credits/2-line status must strip cleanly')
  assert.equal(menuPromptSame(scrCmdA1, scrCmdA2, 'agy'), true, 'Same command with different ticking ActiveItems timer must match')
  assert.equal(menuPromptSame(scrCmdA1, scrCmdB, 'agy'), false, 'Different commands with identical options MUST NOT match in menuPromptSame')

  const subagentScr = [
    'Trajectory — Codebase Researcher',
    '(12 steps)',
    '  1. Read /workspace/demo/main.go',
    'Read-only trajectory',
    'view · use /bots to',
    'return',
  ].join('\n')
  assert.equal(checkDialogReady('agy', subagentScr).ready, false)
  assert.equal(checkDialogReady('agy', subagentScr).reason, 'agy_subagent_view')
  assert.equal(choices(subagentScr, 'agy').length, 0)
  assert.equal(menuPromptSame(subagentScr, subagentScr, 'agy'), false)

  const expandedScr = [
    'Expanded Tool Permission Editor',
    'Requested Permission (Editable):',
    '  rm -rf /workspace/demo/tmp',
    '› 1. Allow',
    '  2. Deny',
    'Enter confirm · Esc cancel',
  ].join('\n')
  assert.equal(checkDialogReady('agy', expandedScr).reason, 'agy_expanded_view')
  assert.equal(choices(expandedScr, 'agy').length, 0)

  const amendScr = [
    'Run this command?',
    '› 1. Yes, allow once',
    '  2. No, deny',
    '> echo amended',
    'Enter submit · Esc cancel',
  ].join('\n')
  assert.equal(checkDialogReady('agy', amendScr).reason, 'agy_amend_active')
  assert.equal(choices(amendScr, 'agy').length, 0)

  // P0-1 regression: Subagent view with embedded approval menu MUST fail closed!
  const subagentEmbeddedApproval = [
    'Viewing subagent: Researcher',
    'Requesting permission for:',
    '  echo test',
    'Run this command?',
    '› 1. Allow once',
    '  2. Deny',
    'Enter confirm · Esc cancel',
  ].join('\n')
  assert.equal(checkDialogReady('agy', subagentEmbeddedApproval).ready, false)
  assert.equal(checkDialogReady('agy', subagentEmbeddedApproval).reason, 'agy_subagent_view')
  assert.equal(choices(subagentEmbeddedApproval, 'agy').length, 0)

  // Historical subagent scrollback followed by an explicit parent PromptModel box
  // (──── / > ... / ────) DOES prove return to the parent session.
  const histSubagentThenPromptBox = [
    'Viewing subagent: Researcher',
    'Read-only trajectory view · use /bots to return',
    '────────────────────────────────────────────',
    '> run echo test',
    '────────────────────────────────────────────',
    'Requesting permission for:',
    '  echo test',
    'Run this command?',
    '› 1. Allow once',
    '  2. Deny',
    'Enter confirm · Esc cancel',
  ].join('\n')
  assert.equal(checkDialogReady('agy', histSubagentThenPromptBox).ready, true)
  assert.equal(choices(histSubagentThenPromptBox, 'agy').length, 2)

  // Historical subagent scrollback followed by a complete parent PromptModel box
  // MUST NOT lock out an active parent approval.
  const histSubagentThenActive = [
    'Trajectory — Codebase Researcher (4 steps)',
    'Read-only trajectory view · use /bots to return',
    'Viewing subagent: Researcher',
    '────────────────────────────────────────────',
    '> go test ./...',
    '────────────────────────────────────────────',
    scrCmdA1,
  ].join('\n')
  assert.equal(checkDialogReady('agy', histSubagentThenActive).ready, true)
  assert.equal(choices(histSubagentThenActive, 'agy').length, 2)

  // P0-1 Round 2 counterexample 1: command preview prose "echo back to parent session"
  // MUST NOT act as a parent-return boundary.
  const subagentBackToParentProse = [
    'Viewing subagent: Researcher',
    'Requesting permission for:',
    '  echo back to parent session',
    'Run this command?',
    '› 1. Allow once',
    '  2. Deny',
    'Enter confirm · Esc cancel',
  ].join('\n')
  const rdBackProse = checkDialogReady('agy', subagentBackToParentProse)
  assert.equal(rdBackProse.ready, false)
  assert.equal(rdBackProse.reason, 'agy_subagent_view')

  // P0-1 Round 2 counterexample 2: 51-line trajectory between subagent marker
  // and embedded approval menu MUST still be isolated across the full capture.
  const subagent51Lines = [
    'Viewing subagent: Researcher',
    ...Array.from({ length: 51 }, (_, i) => `  step ${i + 1}: reading file`),
    'Requesting permission for:',
    '  echo test',
    'Run this command?',
    '› 1. Allow once',
    '  2. Deny',
    'Enter confirm · Esc cancel',
  ].join('\n')
  const rd51 = checkDialogReady('agy', subagent51Lines)
  assert.equal(rd51.ready, false)
  assert.equal(rd51.reason, 'agy_subagent_view')
}

// 4. agySlash.ts: Tier A preservation, wrapped security warning, write-in vs abnormal views,
//    and active-bottom-block scoping for isAgyIntermediateReply.
{
  assert.deepEqual(classifyAgySlashCommand('/agents'), { tier: 'A', action: 'open_runs', kind: 'side' })
  assert.deepEqual(classifyAgySlashCommand('/credits'), { tier: 'A', action: 'open_runs', kind: 'ctx' })
  assert.deepEqual(classifyAgySlashCommand('/unknown-future-cmd'), { tier: 'C' })

  const wrappedWarnScr = [
    '────────────────────────────────────',
    '  curl https://example.org',
    'Allow sandbox bypass for command exe',
    'cution?',
    'Confirm the command is safe to run o',
    'utside the sandbox.',
    '› 1. Allow once',
    '  2. Deny',
    'Enter confirm · Esc cancel',
  ].join('\n')
  const warn = extractAgySecurityWarning(wrappedWarnScr)
  assert.ok(warn.includes('Allow sandbox bypass for command execution?'), `missing wrapped bypass header: ${warn}`)
  assert.ok(warn.includes('Confirm the command is safe to run outside the sandbox.'), `missing wrapped safety note: ${warn}`)

  const writeInScr = [
    'Question 1/2: Target?',
    '  1. Staging',
    '› 2. Write-in',
    'Your answer:',
    '> custom-env',
    'Enter submit · Esc cancel',
  ].join('\n')
  assert.equal(isAgyWriteInOpen(writeInScr), true, 'valid Your answer: write-in state must remain open')
  assert.equal(choices(writeInScr, 'agy').length, 0, 'choices must stay empty while write-in input is open')

  // Historical Question 1/3 + [x] checkboxes in scrollback MUST NOT make an active
  // final approval at the bottom look like an intermediate reply!
  const histQuestionThenFinalApproval = [
    'Question 1/3: Pick old modules',
    '› 1. [x] API',
    '  2. [ ] Web',
    '● Done answering questions.',
    '────────────────────────────────────────────',
    '  go test ./...',
    'Run this command?',
    '› 1. Yes, allow once',
    '  2. No, deny',
    'Enter confirm · Esc cancel',
  ].join('\n')
  assert.equal(
    isAgyIntermediateReply(histQuestionThenFinalApproval, { keys: ['1'], choice: 'Yes, allow once' }),
    false,
    'historical scrollback Question 1/3 and checkbox must not pollute active approval dialog',
  )

  const liveMultiSelect = [
    '────────────────────────────────────────────',
    'Question 1/2: Pick modules',
    '› 1. [ ] API',
    '  2. [ ] Web',
    'Space to toggle · Enter submit · Esc Later',
  ].join('\n')
  assert.equal(
    isAgyIntermediateReply(liveMultiSelect, { keys: ['1'], choice: '[ ] API' }),
    true,
    'active bottom multi-select dialog must still be treated as intermediate',
  )
}

// 5. ReplyDialog.tsx dual-path (modal + inline) handles subagent_view and workspace_trust
{
  const replySrc = readFileSync(join(repoRoot, 'web/src/terminal/ReplyDialog.tsx'), 'utf8')
  assert.ok(replySrc.includes("readonlyReason === 'subagent_view' || readonlyReason === 'workspace_trust'"), 'modal path must handle subagent_view and workspace_trust')
  assert.ok(
    replySrc.includes("inlineReadonlyReason === 'subagent_view' || inlineReadonlyReason === 'workspace_trust'"),
    'inline card path must handle subagent_view and workspace_trust',
  )
  assert.ok(replySrc.includes('AgySpecialReadonlyCard'), 'shared special readonly notice card expected')
  assert.ok(replySrc.includes("if (action === 'later')"), 'escActionLabel must handle later independently')
  assert.ok(
    replySrc.includes('稍后回答 (Esc)') && replySrc.includes('Answer later (Esc)'),
    'ReplyDialog must provide dedicated zh/en copy for later action instead of pressEscSkip',
  )
  assert.ok(!replySrc.includes("case 'later':\n      return 'convo.pressEscSkip'"), 'later must not fall back to pressEscSkip')
}

// 6. Real .230 47-col narrow-screen payloads: default-mode status bar,
//    lipgloss right-clipped key hints, and right-clipped file-edit Esc-disabled footer.
{
  const realTrust47 = [
    'Accessing workspace:',
    '',
    '/tmp/agy-dbg-1797844692',
    '',
    'Do you trust the contents of this project?',
    '',
    'Antigravity CLI requires permission to read,',
    'edit, and execute files here.',
    '',
    '> Yes, I trust this folder',
    '  No, exit',
    '',
    '  ↑/↓ Navigate · enter Confirm',
    '                      Gemini Hydrogen · medium',
  ].join('\n')

  const rdTrust = checkDialogReady('agy', realTrust47)
  assert.equal(rdTrust.ready, true, `real .230 WorkspaceTrustModel failed: ${JSON.stringify(rdTrust)}`)
  assert.equal(rdTrust.choices.length, 2)
  assert.equal(rdTrust.selected, 0)
  assert.equal(question(realTrust47), 'Do you trust the contents of this project?')

  // 2-line wrapped default-mode status bar pair and colon model name
  const wrappedTrust47 = realTrust47.replace(
    '                      Gemini Hydrogen · medium',
    '                      Gemini Hydrogen ·\n  medium',
  )
  assert.equal(checkDialogReady('agy', wrappedTrust47).ready, true, '2-line wrapped default-mode status bar must strip cleanly')
  const colonTrust47 = realTrust47.replace(
    '                      Gemini Hydrogen · medium',
    '                  gemini-api:v1beta · none',
  )
  assert.equal(checkDialogReady('agy', colonTrust47).ready, true, 'colon model default-mode status bar must strip cleanly')

  const realSleep25_47 = [
    'Command',
    '──────────────────────────────────────────────',
    '',
    'Requesting permission for:',
    '   sleep 25',
    '',
    'Run this command?',
    '> 1. Yes, run command',
    '  2. Yes, and always allow in this',
    'conversation for commands that start with',
    "'sleep'",
    '  3. Yes, and always allow for commands that',
    "start with 'sleep' (Persist to",
    'settings.json)',
    '  4. No, cancel',
    '',
    '  ↑/↓ Navigate · tab Amend · ctrl+g edit/expan',
    'esc to cancel     ⚑ 1 needs you · alt+[ agents',
  ].join('\n')

  const rdCmd = checkDialogReady('agy', realSleep25_47)
  assert.equal(rdCmd.ready, true, `real .230 47-col sleep 25 approval failed: ${JSON.stringify(rdCmd)}`)
  assert.equal(rdCmd.choices.length, 4, `expected 4 parsed options, got ${JSON.stringify(rdCmd.choices)}`)
  assert.equal(rdCmd.selected, 0)
  assert.deepEqual(
    rdCmd.choices.map((c) => c.rawLabel ?? c.label),
    [
      'Yes, run command',
      "Yes, and always allow in this conversation for commands that start with 'sleep'",
      "Yes, and always allow for commands that start with 'sleep' (Persist to settings.json)",
      'No, cancel',
    ],
  )
  assert.equal(question(realSleep25_47), 'Run this command?')
  const pbCmd = promptBlock(realSleep25_47)
  assert.ok(
    pbCmd && pbCmd.head === 'Requesting permission for:' && pbCmd.lines.includes('sleep 25'),
    `unexpected promptBlock for sleep 25: ${JSON.stringify(pbCmd)}`,
  )

  for (const clipped of [
    '  ↑/↓ Navigate · tab Amend · ctrl+g edit/ex',
    '  ↑/↓ Navigate · tab Amend · ctrl+g',
    '  ↑/↓ Navigate · tab Amend ·',
    '  ↑/↓ Navigate · enter Select · esc Sk',
  ]) {
    const scr = realSleep25_47.replace('  ↑/↓ Navigate · tab Amend · ctrl+g edit/expan', clipped)
    const rd = checkDialogReady('agy', scr)
    assert.equal(rd.ready, true, `clipped hint ${JSON.stringify(clipped)} failed: ${JSON.stringify(rd)}`)
    assert.equal(rd.choices.length, 4)
  }

  const clippedFileEdit47 = [
    '──────────────────────────────────────────────',
    '  Edit: /workspace/demo/main.go',
    'Accept this file edit?',
    '> 1. Yes, accept',
    '  2. No, reject',
    '',
    '  Esc disabled during file edits — press 1 to ',
  ].join('\n')
  const rdEdit = checkDialogReady('agy', clippedFileEdit47)
  assert.equal(rdEdit.ready, true, `right-clipped file-edit footer failed: ${JSON.stringify(rdEdit)}`)
  assert.equal(rdEdit.choices.length, 2)
  assert.equal(escActionOf(clippedFileEdit47, 'agy'), 'none')
}

// 7. agy AskQuestionModel without trailing '?' (36..120 cols, single & multi-question, wrapped & unwrapped)
//    + ReplyDialog folds() & InlineReply agyMovedOn / settledTailText runtime checks.
{
  const replySrc = readFileSync(join(repoRoot, 'web/src/terminal/ReplyDialog.tsx'), 'utf8')
  const extractDecl = (src, name) => {
    const sf = ts.createSourceFile('ReplyDialog.tsx', src, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    for (const st of sf.statements) {
      if ((ts.isFunctionDeclaration(st) || ts.isClassDeclaration(st)) && st.name?.text === name) {
        const raw = src.slice(st.getStart(sf), st.getEnd()).replace(/^export\s+/, '')
        return ts.transpileModule(raw, {
          compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
        }).outputText
      }
    }
    throw new Error(`decl not found: ${name}`)
  }

  const { folds } = new Function('env', `with (env) {\n${extractDecl(replySrc, 'folds')}\nreturn { folds }\n}`)({
    asksQuestion,
    question,
    choices,
  })

  // 7a. Question 1/1: Pick theme color (no trailing '?') across 36..120 cols with default-mode status bar
  for (const w of widths) {
    const status = `${' '.repeat(Math.max(2, w - 24))}Gemini Hydrogen · medium`
    const scr = [
      '─'.repeat(Math.min(w, 60)),
      '',
      ...wrapSoft('Question 1/1: Pick theme color', w),
      '',
      '> 1. SapphireBlue',
      '  2. CoralRed',
      '  3. Write-in...',
      '',
      '  ↑/↓ Navigate · enter Select · esc Skip',
      status,
    ].join('\n')

    assert.equal(asksQuestion(scr), true, `Question 1/1 (${w}col): asksQuestion must be true`)
    assert.equal(question(scr), 'Pick theme color', `Question 1/1 (${w}col): question mismatch`)
    assert.equal(choices(scr, 'agy').length, 3, `Question 1/1 (${w}col): choices length must be 3`)
    assert.equal(folds({ text: scr, digest: 'd-q1', cut: false }), true, `Question 1/1 (${w}col): folds() must fold screen`)
  }

  // Decorated rule header, colon-on-own-line + parenthetical hint, CJK wrapped
  {
    const decorated = [
      '──────────────────────────────────────────────',
      '── Question 1/1 ──',
      'Pick theme color',
      '(Choose one)',
      '> 1. SapphireBlue',
      '  2. CoralRed',
      '  3. Write-in...',
      '  ↑/↓ Navigate · enter Select · esc Skip',
      '                      Gemini Hydrogen · medium',
    ].join('\n')
    assert.equal(asksQuestion(decorated), true)
    assert.equal(question(decorated), 'Pick theme color')
    assert.equal(folds({ text: decorated, digest: 'd-dec', cut: false }), true)

    const cjkWrapped = [
      '────────────────────────────────────',
      'Question 1/1: 请选择你偏好的',
      '界面主题颜色',
      '> 1. 浅色',
      '  2. 深色',
      '  3. Write-in...',
      '  ↑/↓ Navigate · enter Select · esc Skip',
      '              Gemini Hydrogen · medium',
    ].join('\n')
    assert.equal(asksQuestion(cjkWrapped), true)
    assert.equal(question(cjkWrapped), '请选择你偏好的界面主题颜色')
    assert.equal(folds({ text: cjkWrapped, digest: 'd-cjk', cut: false }), true)

    // ToolConfirmationModel and abnormal agy views must NOT return true for asksQuestion
    const cmdConfirm = [
      '──────────────────────────────────────────────',
      '  echo ok',
      'Run this command?',
      '> 1. Yes, run command',
      '  2. No, cancel',
      '  ↑/↓ Navigate · enter Confirm · esc Cancel',
      '                      Gemini Hydrogen · medium',
    ].join('\n')
    assert.equal(asksQuestion(cmdConfirm), false, 'ToolConfirmationModel must not be classified as asksQuestion')

    const writeInOpen = [
      'Question 1/1: Pick theme color',
      '  1. SapphireBlue',
      '> 2. Write-in...',
      'Your answer:',
      '> teal',
      'Enter submit · Esc cancel',
    ].join('\n')
    assert.equal(asksQuestion(writeInOpen), false, 'Write-in open must not return true for asksQuestion')
  }

  // 7b. Multi-question Question 1/2: Select target region (no trailing '?', wrapped across 2 lines at 38 cols)
  {
    const wrapped38 = [
      '──────────────────────────────────────',
      '',
      'Question 1/2: Select target',
      'region',
      '',
      '> 1. us-east-1',
      '  2. eu-west-1',
      '  3. Write-in...',
      '',
      '  ↑/↓ Navigate · enter Select · esc Sk',
      '              Gemini Hydrogen · medium',
    ].join('\n')
    assert.equal(asksQuestion(wrapped38), true, 'multi-question wrapped 38-col asksQuestion must be true')
    assert.equal(question(wrapped38), 'Question 1/2: Select target region')
    assert.equal(choices(wrapped38, 'agy').length, 3)
    assert.equal(folds({ text: wrapped38, digest: 'd-q12', cut: false }), true)

    const wrappedPrefix36 = [
      '────────────────────────────────────',
      'Question',
      '1/2: Select target',
      'region',
      '> 1. us-east-1',
      '  2. eu-west-1',
      '  ↑/↓ Navigate · enter Select · esc Skip',
      '            Gemini Hydrogen · medium',
    ].join('\n')
    assert.equal(asksQuestion(wrappedPrefix36), true, '2-line wrapped Question prefix must match')
    assert.equal(question(wrappedPrefix36), 'Question 1/2: Select target region')

    const multiDecorated = [
      '──────────────────────────────────────',
      '── Question 1/2 ──',
      'Select target region',
      '> 1. us-east-1',
      '  2. eu-west-1',
      '  ↑/↓ Navigate · enter Select · esc Skip',
      '              Gemini Hydrogen · medium',
    ].join('\n')
    assert.equal(asksQuestion(multiDecorated), true)
    assert.equal(question(multiDecorated), 'Question 1/2: Select target region')

    // Multi-question with trailing '?' preserves existing Question 1/2: prefix
    const withQMark = [
      'Question 1/2: Choose environment?',
      '› 1. Staging',
      '  2. Production',
      'Enter Select · Esc Later',
    ].join('\n')
    assert.equal(asksQuestion(withQMark), true)
    assert.equal(question(withQMark), 'Question 1/2: Choose environment?')
  }

  // 7c. Runtime InlineReply checks for agyMovedOn, settledTailText, folds(), and reportScreenFallback suppression.
  {
    const makeRunner = () => {
      const states = []
      const refs = []
      const effects = []
      let sIdx = 0
      let rIdx = 0
      let eIdx = 0
      let pendingEffects = []
      let timers = []
      let nextTid = 1
      const fakeSetTimeout = (fn, ms = 0) => {
        const id = nextTid++
        timers.push({ id, fn, ms, cleared: false })
        return id
      }
      const fakeClearTimeout = (id) => {
        for (const tm of timers) if (tm.id === id) tm.cleared = true
      }
      const depsChanged = (a, b) => !a || !b || a.length !== b.length || a.some((v, i) => !Object.is(v, b[i]))
      const hooks = {
        useState(init) {
          const i = sIdx++
          if (i >= states.length) states.push(typeof init === 'function' ? init() : init)
          return [
            states[i],
            (v) => {
              states[i] = typeof v === 'function' ? v(states[i]) : v
            },
          ]
        },
        useRef(init) {
          const i = rIdx++
          if (i >= refs.length) refs.push({ current: init })
          return refs[i]
        },
        useEffect(fn, deps) {
          const i = eIdx++
          const prev = effects[i]
          if (!prev || depsChanged(prev.deps, deps)) {
            pendingEffects.push({ i, fn, deps, prevCleanup: prev?.cleanup })
          }
        },
        useLayoutEffect(fn, deps) {
          hooks.useEffect(fn, deps)
        },
        useContext() {
          return () => {}
        },
      }
      return {
        hooks,
        timers: () => timers,
        fakeSetTimeout,
        fakeClearTimeout,
        fireTimersAtOrAbove(minMs) {
          const toRun = timers.filter((tm) => !tm.cleared && tm.ms >= minMs)
          for (const tm of toRun) {
            tm.cleared = true
            tm.fn()
          }
        },
        renderOnce(fn) {
          sIdx = 0
          rIdx = 0
          eIdx = 0
          pendingEffects = []
          const tree = fn()
          const toRun = pendingEffects.slice()
          pendingEffects = []
          for (const eff of toRun) {
            if (typeof eff.prevCleanup === 'function') eff.prevCleanup()
            const cleanup = eff.fn()
            effects[eff.i] = { deps: eff.deps, cleanup }
          }
          return tree
        },
        cleanup() {
          for (const eff of effects) if (typeof eff?.cleanup === 'function') eff.cleanup()
          for (const tm of timers) tm.cleared = true
        },
      }
    }

    const findNodes = (node, pred, out = []) => {
      if (!node || typeof node !== 'object') return out
      if (Array.isArray(node)) {
        for (const item of node) findNodes(item, pred, out)
        return out
      }
      if (React.isValidElement(node)) {
        if (pred(node)) out.push(node)
        if (node.props && 'children' in node.props) findNodes(node.props.children, pred, out)
      }
      return out
    }

    const loadInlineRuntime = (runner, { fallbackCalls }) => {
      const PanelWindowStub = (props) => React.createElement('div', { 'data-panel-window': '1', ...props })
      const ApprovalStatusRowStub = ({ text }) => React.createElement('div', { 'data-approval-status': text }, text)
      const code = [
        extractDecl(replySrc, 'escLabelKey'),
        extractDecl(replySrc, 'escActionLabel'),
        extractDecl(replySrc, 'folds'),
        extractDecl(replySrc, 'useReply'),
        extractDecl(replySrc, 'useConfirm'),
        extractDecl(replySrc, 'InlineReply'),
      ].join('\n')
      const out = new Function('env', `with (env) {\n${code}\nreturn { InlineReply }\n}`)({
        React,
        Fragment: React.Fragment,
        ...runner.hooks,
        setTimeout: runner.fakeSetTimeout,
        clearTimeout: runner.fakeClearTimeout,
        window: { setTimeout: runner.fakeSetTimeout, clearTimeout: runner.fakeClearTimeout },
        document: { visibilityState: 'visible', hidden: false },
        t: (k) => k,
        relTime: () => '',
        ApiError: class extends Error {},
        errorText: (e) => String(e),
        isCorraldUnknownResult: () => false,
        isPaneOwnershipErrorCode: () => false,
        readSessionsNow: () => {},
        useToast: () => () => {},
        useWhenGone: () => ({ back() {}, gone() {} }),
        getReplyDraft: () => '',
        keepReplyDraft: () => {},
        normalizeInlineText: (s) => s,
        keepShown: (s) => s,
        choices,
        asksQuestion,
        question,
        promptBlock,
        promptRegion,
        trimPlainLines: (ls) => ls,
        screenColsOf: () => 47,
        ScreenText: ({ lines }) => React.createElement('span', null, lines.join('\n')),
        shownLines: 40,
        isTouchOnly: false,
        isNonToolStartupMenu: () => false,
        terminalOnlyStartupReason: () => null,
        escActionOf,
        codexAsk: () => null,
        codexMenu: () => null,
        codexOptions: () => [],
        codexQuestionKey: () => null,
        devinAsk: () => null,
        readAskScreen: () => ({ kind: 'unknown' }),
        askLead: () => undefined,
        reviewAsDrawn: () => false,
        readNoticeDialog: () => false,
        reportScreenFallback: (agent, text, sid) => fallbackCalls.push({ agent, text, sid }),
        PanelWindow: PanelWindowStub,
        LoadError: () => null,
        RotateCw: () => null,
        ShieldAlert: () => null,
        extractAgySecurityWarning,
        isAgyWriteInOpen,
        isAgyIntermediateReply,
        isAgySteerChoice: () => false,
        AskHookHint: () => null,
        asksFromScreen: () => false,
        AskPanel: () => null,
        PlanPanel: () => null,
        ReviewPanel: () => null,
        AmendBox: () => null,
        ApprovalStatusRow: ApprovalStatusRowStub,
        ReadonlyApprovalCard: () => React.createElement('div', { 'data-ro': '1' }),
        shouldShowReadonlyApproval: () => false,
        askOn: () => -1,
        planOn: () => false,
        screenCall: () => undefined,
        useDrive: () => ({ busy: false, inFlight: () => false, error: '', unsure: false, refusalCode: '', drive: async () => {} }),
        askRefusalText: (e) => String(e),
        isRefusalRecorded: () => false,
        appendRefusalRecorded: (s) => s,
        useFreshAsk: () => false,
        useAnswerKeys: () => {},
        ShowTerminal: { _currentValue: () => {} },
        isAskCooldownActive: () => false,
        classifyNotWaitingScreen: () => 'dismissed',
        isLocalResolvedStatusActive: () => true,
        receiptMatchesActivePrompt: () => false,
        formatReceiptText: () => '',
        resolveAuthoritativeCommand: () => ({ lines: null, fromLog: false }),
        agentName: () => 'Antigravity',
        choiceText: (s) => ({ text: s, original: '' }),
        lasting: () => '',
        questionText: (s) => s,
        PERM_OUTCOME_TTL_MS: 60000,
      })
      return { ...out, PanelWindowStub, ApprovalStatusRowStub }
    }

    const histScrollback = [
      'Question 1/1: Earlier question',
      '> 1. First',
      '  2. Second',
      '  ↑/↓ Navigate · enter Select · esc Skip',
      ...Array.from({ length: 14 }, (_, i) => `● output line ${i + 1}`),
    ]

    // 7c-1: agy busy screen & idle PromptModel with historical ↑/↓ Navigate in scrollback MUST NOT enter shownLive or call reportScreenFallback.
    for (const tc of [
      {
        name: 'busy_turn_after_scrollback',
        text: [
          ...histScrollback,
          '⠋ Applying theme changes...',
          'esc to cancel              Gemini Hydrogen · medium',
        ].join('\n'),
      },
      {
        name: 'idle_prompt_model_after_scrollback',
        text: [
          ...histScrollback,
          '──────────────────────────────────────────────',
          '> ',
          '──────────────────────────────────────────────',
          '? for shortcuts      Gemini Hydrogen · medium',
        ].join('\n'),
      },
      {
        name: 'idle_prompt_model_with_queued_message',
        text: [
          ...histScrollback,
          '──────────────────────────────────────────────',
          '> ',
          '──────────────────────────────────────────────',
          '  ↳ follow up next step',
          'Press up to edit queued messages · Alt+M to send immediately',
          '? for shortcuts      Gemini Hydrogen · medium',
        ].join('\n'),
      },
      {
        name: 'narrow_47col_busy_prompt_model_bare_esc_to_cancel',
        text: [
          ...histScrollback,
          '───────────────────────────────────────────────',
          '>',
          '───────────────────────────────────────────────',
          'esc to cancel',
        ].join('\n'),
      },
      {
        name: 'prompt_model_separating_hist_modal_from_esc_to_cancel',
        text: [
          'Question 1/1: Earlier question',
          '> 1. First',
          '  ↑/↓ Navigate · enter Select · esc Skip',
          '───────────────────────────────────────────────',
          '> ',
          '───────────────────────────────────────────────',
          'esc to cancel              Gemini Hydrogen · medium',
        ].join('\n'),
      },
    ]) {
      const fallbackCalls = []
      let refreshCount = 0
      const runner = makeRunner()
      const { InlineReply, PanelWindowStub } = loadInlineRuntime(runner, { fallbackCalls })
      const target = {
        key: `agy-moved-${tc.name}`,
        agent: 'agy',
        live: { sid: 'sid-1', press: () => ({}) },
        screen: () => Promise.resolve({ text: tc.text, digest: `dig-${tc.name}` }),
        reply: async () => {},
      }
      const render = () =>
        runner.renderOnce(() =>
          InlineReply({ target, active: true, held: () => false, onRefreshStatus: () => refreshCount++ }),
        )
      render()
      for (let i = 0; i < 6; i++) await Promise.resolve()
      const initialTree = render()
      assert.equal(findNodes(initialTree, (el) => el.type === PanelWindowStub).length, 0, `${tc.name}: must not render PanelWindow before paintGaveUp`)
      assert.equal(fallbackCalls.length, 0, `${tc.name}: must not call reportScreenFallback before paintGaveUp`)
      assert.ok(refreshCount >= 1, `${tc.name}: agyMovedOn must trigger onRefreshStatus`)

      // Even after the 3.5s paintGaveUp timer fires, agyMovedOn returns null and never fires reportScreenFallback.
      runner.fireTimersAtOrAbove(3500)
      const afterTree = render()
      assert.equal(afterTree, null, `${tc.name}: after settling, agyMovedOn must return null instead of raw-screen card`)
      assert.equal(fallbackCalls.length, 0, `${tc.name}: must NEVER call reportScreenFallback after paintGaveUp`)
      runner.cleanup()
    }

    // 7c-2: Genuine unrecognized agy modal overlays MUST NOT be treated as agyMovedOn (they must enter shownLive & render PanelWindow).
    for (const tc of [
      {
        name: 'hooks_overlay',
        text: [
          'Hooks',
          '> pre-tool-use',
          '  post-tool-use',
          '  ↑/↓ Navigate · Esc close',
        ].join('\n'),
        needsGiveUp: false,
      },
      {
        name: 'hooks_overlay_below_historical_esc_to_cancel',
        text: [
          'esc to cancel     Gemini · medium',
          'Hooks',
          '> pre-tool-use',
          '  post-tool-use',
          '  ↑/↓ Navigate · Esc close',
        ].join('\n'),
        needsGiveUp: false,
      },
      {
        name: 'hooks_overlay_below_historical_esc_to_cancel_cursor_only',
        text: [
          'esc to cancel     Gemini · medium',
          'Hooks',
          '> pre-tool-use',
          '  post-tool-use',
        ].join('\n'),
        needsGiveUp: true,
      },
      {
        name: 'hooks_overlay_above_esc_to_cancel_needs_you',
        text: [
          'esc to cancel     Gemini · medium',
          'Hooks',
          '> pre-tool-use',
          '  post-tool-use',
          '  ↑/↓ Navigate · Esc close',
          'esc to cancel     ⚑ 1 needs you · alt+[ agents',
        ].join('\n'),
        needsGiveUp: false,
      },
      {
        name: 'hooks_overlay_above_esc_to_cancel_gemini_status',
        text: [
          'esc to cancel     Gemini · medium',
          'Hooks',
          '> pre-tool-use',
          '  post-tool-use',
          '  ↑/↓ Navigate · Esc close',
          'esc to cancel     Gemini · medium',
        ].join('\n'),
        needsGiveUp: false,
      },
      {
        name: 'feedback_survey_modal',
        text: [
          "How's the CLI experience so far? Help us improve:",
          '[1] Good  [2] Fine  [3] Bad  [0] Skip',
          '? for shortcuts   auto · Gemini Carbon · high',
        ].join('\n'),
        needsGiveUp: true,
      },
      {
        name: 'unrecognized_notice_bare_esc_to_cancel_no_prompt_box',
        text: [
          '───────────────────────────────────────────────',
          'Some notice',
          'esc to cancel',
        ].join('\n'),
        needsGiveUp: false,
      },
    ]) {
      const fallbackCalls = []
      let refreshCount = 0
      const runner = makeRunner()
      const { InlineReply, PanelWindowStub } = loadInlineRuntime(runner, { fallbackCalls })
      const target = {
        key: `agy-modal-${tc.name}`,
        agent: 'agy',
        live: { sid: 'sid-modal', press: () => ({}) },
        screen: () => Promise.resolve({ text: tc.text, digest: `dig-${tc.name}` }),
        reply: async () => {},
      }
      const render = () =>
        runner.renderOnce(() =>
          InlineReply({ target, active: true, held: () => false, onRefreshStatus: () => refreshCount++ }),
        )
      render()
      for (let i = 0; i < 6; i++) await Promise.resolve()
      let tree = render()
      if (tc.needsGiveUp) {
        runner.fireTimersAtOrAbove(3500)
        tree = render()
      }
      assert.equal(
        findNodes(tree, (el) => el.type === PanelWindowStub).length,
        1,
        `${tc.name}: unrecognized modal overlay must still render PanelWindow`,
      )
      assert.equal(fallbackCalls.length, 1, `${tc.name}: unrecognized modal overlay must still report fallback`)
      assert.equal(refreshCount, 0, `${tc.name}: unrecognized modal overlay must NOT be classified as agyMovedOn`)
      runner.cleanup()
    }

    // 7c-3: Answering an agy AskQuestionModel card folds screen behind 'convo.showScreen', renders question heading,
    //       and keeps ApprovalStatusRow ('convo.answeredHere') when subsequent screen polls show busy/idle agy.
    {
      const fallbackCalls = []
      let refreshCount = 0
      const askScreen = [
        '──────────────────────────────────────────────',
        '',
        'Question 1/1: Pick theme color',
        '',
        '> 1. SapphireBlue',
        '  2. CoralRed',
        '  3. Write-in...',
        '',
        '  ↑/↓ Navigate · enter Select · esc Skip',
        '                      Gemini Hydrogen · medium',
      ].join('\n')
      const busyScreen1 = [
        ...histScrollback,
        '⠋ Applying SapphireBlue...',
        'esc to cancel              Gemini Hydrogen · medium',
      ].join('\n')
      const idleScreen2 = [
        ...histScrollback,
        '──────────────────────────────────────────────',
        '> ',
        '──────────────────────────────────────────────',
        '? for shortcuts      Gemini Hydrogen · medium',
      ].join('\n')
      const screenSeq = [
        { text: askScreen, digest: 'dig-ask-1', instance_id: 'agy:1:0:AskQuestion:abcdef1234567890' },
        { text: busyScreen1, digest: 'dig-busy-2' },
        { text: idleScreen2, digest: 'dig-idle-3' },
      ]
      let readIdx = 0
      const runner = makeRunner()
      const { InlineReply, ApprovalStatusRowStub } = loadInlineRuntime(runner, { fallbackCalls })
      const target = {
        key: 'agy-ask-fold-and-transition',
        agent: 'agy',
        live: { sid: 'sid-ask', press: () => ({}) },
        screen: () => Promise.resolve(screenSeq[Math.min(readIdx++, screenSeq.length - 1)]),
        reply: async () => {},
      }
      const render = () =>
        runner.renderOnce(() =>
          InlineReply({ target, active: true, held: () => false, onRefreshStatus: () => refreshCount++ }),
        )
      render()
      for (let i = 0; i < 6; i++) await Promise.resolve()
      const askTree = render()
      const heading = findNodes(askTree, (el) => el.props?.className === 'convo-ask-q')[0]
      assert.equal(heading?.props?.children, 'Pick theme color', 'AskQuestionModel must render extracted question heading')
      assert.equal(findNodes(askTree, (el) => el.type === 'pre' && el.props?.className === 'reply-screen').length, 0, 'AskQuestionModel must fold raw <pre> screen by default')
      const showBtn = findNodes(askTree, (el) => el.type === 'button' && el.props?.children === 'convo.showScreen')
      assert.equal(showBtn.length, 1, 'AskQuestionModel must provide showScreen toggle button')

      // Click option 1 ("SapphireBlue") -> transitions to sent ("convo.answeredHere")
      const optBtns = findNodes(askTree, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
      assert.equal(optBtns.length, 3)
      optBtns[0].props.onClick()
      for (let i = 0; i < 6; i++) await Promise.resolve()
      let tree = render()
      assert.equal(findNodes(tree, (el) => el.type === ApprovalStatusRowStub && el.props?.text === 'convo.answeredHere').length, 1)

      // Poll twice (2000ms timer x2) to receive busyScreen1 and idleScreen2: otherReads MUST NOT clearSent()!
      runner.fireTimersAtOrAbove(2000)
      for (let i = 0; i < 6; i++) await Promise.resolve()
      tree = render()
      runner.fireTimersAtOrAbove(2000)
      for (let i = 0; i < 6; i++) await Promise.resolve()
      tree = render()
      assert.equal(
        findNodes(tree, (el) => el.type === ApprovalStatusRowStub && el.props?.text === 'convo.answeredHere').length,
        1,
        'subsequent busy/idle agy polls must keep answeredHere receipt instead of clearing sent into fallback',
      )
      assert.equal(fallbackCalls.length, 0, 'answering AskQuestionModel and transitioning to busy/idle must never fire reportScreenFallback')
      assert.ok(refreshCount >= 1, 'transitioning to busy/idle after answer must trigger onRefreshStatus')
      runner.cleanup()
    }
  }
}

console.log('test-agy-classfix-dialog.mjs: ALL PASSED')
