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
const agySlashUrl = transpileDataUrl('web/src/terminal/agySlash.ts')

const { checkDialogReady, choices, escActionOf, menuPromptSame, promptBlock, question } = await import(menuUrl)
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

console.log('test-agy-classfix-dialog.mjs: ALL PASSED')
