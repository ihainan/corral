import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

// Extensionless relative .ts resolver (runs directly on Node >= 22 without a bundler).
registerHooks({
  resolve(specifier, context, nextResolve) {
    if ((specifier.startsWith('./') || specifier.startsWith('../')) && context.parentURL?.startsWith('file://')) {
      const base = resolve(dirname(fileURLToPath(context.parentURL)), specifier)
      for (const ext of ['', '.ts']) {
        if (existsSync(base + ext)) {
          return { url: pathToFileURL(base + ext).href, shortCircuit: true }
        }
      }
    }
    return nextResolve(specifier, context)
  },
})

const { ApiError } = await import('../src/api.ts')
const { choices, promptBlock, splitAskedBlock } = await import('../src/terminal/menu.ts')
const { plainPanelText, rememberPanelScreen, sendPanelKeySteadily } = await import('../src/terminal/panelSteady.ts')
const { countsDown, steadySame } = await import('../src/terminal/steadyReply.ts')
const { tmuxWaitTextFromScreen } = await import('../src/terminal/tmuxRow.ts')

const waitFmt = {
  waitApprove: (s) => `等你批准：${s}`,
  waitAnswer: (s) => `等你回答：${s}`,
  questionText: (q) => q,
  waitKindLabel: (k) => (k === 'approve' ? '需要批准' : k),
}

const here = dirname(fileURLToPath(import.meta.url))
const fixturesDir = resolve(here, '..', '..', 'testdata', 'screens')
const loadFixture = (name) => readFileSync(join(fixturesDir, `${name}.txt`), 'utf8').replace(/\n$/, '')

// 1. All 4 real Claude Code 2.1.340 parse-check samples recognize as Bash command approval,
//    with promptBody equal to the command lines only (matching backend RawSubjectBody)
//    and promptNote carrying description, parse warning, and countdown.
const wantCmdLines = [
  'for x in 1 2; do if grep -qiE "quota|429" /dev/null; then [ -z "${seen[q$x]}" ] && echo "p138$x quota";',
  'seen[q$x]=1; else seen[q$x]=; fi; done; echo done',
]
const wantCmdBody = wantCmdLines.join('\n')
const sampleExpects = [
  { name: 'menu-claude-parsecheck-2.1.340', clipped: false, commandClipped: false, countdown: false, hasDesc: true },
  { name: 'menu-claude-parsecheck-2.1.340-short', clipped: true, commandClipped: false, countdown: false, hasDesc: false },
  { name: 'menu-claude-parsecheck-auto-2.1.340', clipped: false, commandClipped: false, countdown: true, hasDesc: true },
  { name: 'menu-claude-parsecheck-auto-short-2.1.340', clipped: true, commandClipped: true, countdown: true, hasDesc: false },
]
for (const tc of sampleExpects) {
  const txt = loadFixture(tc.name)
  const opts = choices(txt, 'claude')
  assert.deepEqual(
    opts.map((o) => ({ key: o.key, label: o.label })),
    [
      { key: '1', label: 'Yes' },
      { key: '2', label: 'No' },
    ],
    `${tc.name}: choices mismatch`,
  )
  assert.deepEqual(opts[0].keys, ['enter'], `${tc.name}: Yes should send enter`)
  assert.deepEqual(opts[1].keys, ['down', 'enter'], `${tc.name}: No should send down+enter`)
  const blk = promptBlock(txt)
  assert.ok(blk, `${tc.name}: promptBlock expected non-null`)
  assert.equal(blk.head, 'Bash command', `${tc.name}: head mismatch`)
  assert.equal(!!blk.clipped, tc.clipped, `${tc.name}: clipped mismatch`)
  assert.equal(!!blk.commandClipped, tc.commandClipped, `${tc.name}: commandClipped mismatch`)
  assert.deepEqual(blk.lines, wantCmdLines, `${tc.name}: promptBlock.lines must equal command lines only`)
  assert.equal(blk.promptBody, wantCmdBody, `${tc.name}: promptBody must equal command itself`)
  assert.equal(typeof blk.promptNote, 'string', `${tc.name}: promptNote must be a string`)
  assert.ok(!/^\s*│/m.test(blk.promptNote), `${tc.name}: promptNote must strip │ prefix`)
  assert.ok(blk.promptNote.includes("Claude Code can't be sure"), `${tc.name}: promptNote missing parse warning`)
  assert.equal(
    blk.promptNote.includes('Check reports for quota errors'),
    tc.hasDesc,
    `${tc.name}: promptNote description presence mismatch`,
  )
  assert.equal(
    blk.promptNote.includes('will automatically block this request in'),
    tc.countdown,
    `${tc.name}: promptNote countdown presence mismatch`,
  )

  const parts = splitAskedBlock(blk)
  assert.equal(parts.commandClipped, tc.commandClipped, `${tc.name}: splitAskedBlock commandClipped mismatch`)
  assert.deepEqual(parts.desc, tc.hasDesc ? ['Check reports for quota errors'] : [], `${tc.name}: desc mismatch`)
  assert.deepEqual(parts.main, wantCmdLines, `${tc.name}: extracted command lines mismatch`)
  assert.ok(
    parts.notes.some((n) => n.includes("Claude Code can't be sure")),
    `${tc.name}: warning note missing`,
  )
  assert.ok(
    !parts.notes.some((n) => n.includes('Check reports for quota errors')),
    `${tc.name}: description must not duplicate inside trailing notes`,
  )
  assert.equal(
    parts.notes.some((n) => n.includes('will automatically block this request in')),
    tc.countdown,
    `${tc.name}: countdown note presence mismatch`,
  )
  assert.ok(
    tmuxWaitTextFromScreen(txt, 'claude', waitFmt).startsWith('等你批准：for x in 1 2;'),
    `${tc.name}: tmuxWaitTextFromScreen should show command line`,
  )
  assert.equal(countsDown(txt), tc.countdown, `${tc.name}: countsDown mismatch`)
}

// 1b. Two-dashed-rule Bash prompt with description only (no warning/countdown) keeps desc in promptNote without duplicating into notes.
{
  const permTxt = loadFixture('menu-claude-bash-permission')
  const blk = promptBlock(permTxt)
  assert.ok(blk, 'menu-claude-bash-permission: promptBlock expected non-null')
  assert.equal(blk.promptBody, 'touch approved-2.txt && ls -l approved-2.txt')
  assert.deepEqual(blk.lines, ['touch approved-2.txt && ls -l approved-2.txt'])
  assert.equal(blk.promptNote, 'Create empty file approved-2.txt')
  const parts = splitAskedBlock(blk)
  assert.deepEqual(parts.desc, ['Create empty file approved-2.txt'])
  assert.deepEqual(parts.main, ['touch approved-2.txt && ls -l approved-2.txt'])
  assert.deepEqual(parts.notes, [])
  assert.equal(parts.commandClipped, false)
}

// 1c. Non-Claude callers (Codex/Devin) pass plain lines/reason to splitAskedBlock without interference.
{
  const parts = splitAskedBlock({ lines: ['$ pytest -q'], reason: 'Run unit tests' })
  assert.deepEqual(parts, { desc: ['Run unit tests'], main: ['$ pytest -q'], notes: [], commandClipped: false })
}

// 2. Clipped pane with 0 visible command lines (only warning + countdown + prompt) must NOT fabricate command lines.
const hiddenCmdScreen = [
  " │ Claude Code can't be sure it read this command the way the shell will, so it can't rule out a dangerous",
  " │ removal. Read the command, and don't go ahead if you can't tell what it does.",
  ' ⚠ Claude Code will automatically block this request in 0:18, to avoid holding up',
  ' an unattended session',
  '',
  ' Do you want to proceed?',
  ' ❯ 1. Yes',
  '   2. No',
  ' ↑ 14 more lines',
  ' Esc to cancel · Tab to amend · ctrl+x r to report unwanted prompt',
].join('\n')
{
  const blk = promptBlock(hiddenCmdScreen)
  assert.ok(blk, 'hiddenCmdScreen: promptBlock expected non-null')
  assert.equal(blk.head, 'Bash command')
  assert.equal(blk.clipped, true)
  assert.equal(blk.commandClipped, true)
  assert.deepEqual(blk.lines, [], 'hiddenCmdScreen must not fabricate command lines from warning text')
  assert.equal(blk.promptBody, '')
  assert.equal(typeof blk.promptNote, 'string')
  assert.ok(!/^\s*│/m.test(blk.promptNote), 'hiddenCmdScreen promptNote must strip │ prefix')
  assert.ok(blk.promptNote.includes("Claude Code can't be sure"))
  assert.ok(blk.promptNote.includes('will automatically block this request in 0:18'))
  const parts = splitAskedBlock(blk)
  assert.equal(parts.commandClipped, true)
  assert.deepEqual(parts.main, [], 'hiddenCmdScreen must not fabricate command lines from warning text')
  assert.equal(parts.notes.length, 2)
  assert.ok(parts.notes[1].includes('an unattended session'), 'wrapped countdown should rejoin into one note')
  assert.equal(tmuxWaitTextFromScreen(hiddenCmdScreen, 'claude', waitFmt), '需要批准')
  assert.ok(countsDown(hiddenCmdScreen), 'wrapped 2-line countdown should be detected')
}

// 3. Plain unrelated output (even with a dashed rule and question + Yes/No, but no Claude cues) must return promptBlock === null.
assert.equal(promptBlock('rm -rf /important\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No'), null)
const plainWithDash = [
  'Some ordinary script output',
  '╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌',
  'Do you want to proceed?',
  '❯ 1. Yes',
  '  2. No',
].join('\n')
assert.equal(promptBlock(plainWithDash), null, 'ordinary text + dashed rule + question + Yes/No without Claude cues must NOT match')
assert.equal(
  promptBlock(`${plainWithDash}\nEsc to cancel`),
  null,
  'ordinary text + dashed rule + Esc to cancel without Claude cues must NOT match',
)
// Each of the 4 Claude Code-specific cues enables clipped Bash command recognition.
for (const [label, screen] of [
  ['up_scroll_hint', `${plainWithDash}\n↑ 4 more lines`],
  ['tab_to_amend', `${plainWithDash}\nTab to amend · Esc to cancel`],
  [
    'parse_check_warning',
    [
      ' │ echo hello',
      '╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌',
      " │ Claude Code can't be sure it read this command the way the shell will.",
      'Do you want to proceed?',
      '❯ 1. Yes',
      '  2. No',
    ].join('\n'),
  ],
  [
    'countdown_sentence',
    [
      ' │ echo hello',
      '╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌',
      ' ⚠ Claude Code will automatically block this request in 0:42, to avoid holding up an unattended session',
      'Do you want to proceed?',
      '❯ 1. Yes',
      '  2. No',
    ].join('\n'),
  ],
]) {
  const blk = promptBlock(screen)
  assert.ok(blk && blk.head === 'Bash command' && blk.clipped === true, `${label}: expected clipped Bash command, got ${JSON.stringify(blk)}`)
}

// 4. PanelWindow countdown retry via sendPanelKeySteadily (reusing steadyReply.ts).
const shortAPlain = loadFixture('menu-claude-parsecheck-auto-short-2.1.340')
const shortA = shortAPlain.replace(
  '⚠ Claude Code will automatically block this request in 1:26, to avoid holding up an unattended session',
  '\x1b[38;5;220m⚠ Claude Code will automatically block this request in 1:26, to avoid holding up an unattended session\x1b[39m',
)
const shortB = shortA.replace('1:26', '1:23')
const shortRise = shortA.replace('1:26', '1:29')
const shortDiffCmd = shortB.replace('echo done', 'rm -rf /tmp/evil')
const shortDiffCur = shortB.replace('❯ 1. Yes\n   2. No', '  1. Yes\n ❯ 2. No')

assert.equal(steadySame(plainPanelText(shortA), 1000, plainPanelText(shortB), 4000), true)
assert.equal(steadySame(plainPanelText(shortA), 1000, plainPanelText(shortDiffCmd), 4000), false)
assert.equal(steadySame(plainPanelText(shortA), 1000, plainPanelText(shortDiffCur), 4000), false)
assert.equal(steadySame(plainPanelText(shortA), 1000, plainPanelText(shortRise), 4000), false)

// 4a. Only countdown ticked (1:26 -> 1:23 over 3s): first send gets screen_changed, retries with new digest and succeeds.
{
  const realNow = Date.now
  let fakeNow = 1_700_000_000_000
  Date.now = () => fakeNow
  try {
    const d1 = 'a'.repeat(64)
    const d2 = 'b'.repeat(64)
    rememberPanelScreen(shortA, d1)
    const sentDigests = []
    const res = await sendPanelKeySteadily({
      digest: d1,
      retry: true,
      alive: () => true,
      send: async ({ digest }) => {
        sentDigests.push(digest)
        if (digest === d1) throw new ApiError(409, 'screen_changed', 'screen changed')
        return { ok: true, digest: d2 }
      },
      look: async () => {
        fakeNow += 3000
        return { text: shortB, digest: d2 }
      },
    })
    assert.deepEqual(sentDigests, [d1, d2], 'should retry Enter with refreshed countdown digest')
    assert.deepEqual(res, { ok: true, digest: d2 })
  } finally {
    Date.now = realNow
  }
}

// 4b. Substantive change (command changed while countdown ticked over 3s): MUST still be rejected with screen_changed.
{
  const realNow = Date.now
  let fakeNow = 1_700_000_010_000
  Date.now = () => fakeNow
  try {
    const d1 = 'c'.repeat(64)
    const d2 = 'd'.repeat(64)
    rememberPanelScreen(shortA, d1)
    const sentDigests = []
    await assert.rejects(
      () =>
        sendPanelKeySteadily({
          digest: d1,
          retry: true,
          alive: () => true,
          send: async ({ digest }) => {
            sentDigests.push(digest)
            throw new ApiError(409, 'screen_changed', 'screen changed')
          },
          look: async () => {
            fakeNow += 3000
            return { text: shortDiffCmd, digest: d2 }
          },
        }),
      (e) => e instanceof ApiError && e.code === 'screen_changed',
    )
    assert.deepEqual(sentDigests, [d1], 'must NOT retry when command changed')
  } finally {
    Date.now = realNow
  }
}

// 4c. Cursor moved (1. Yes -> 2. No over 3s): MUST still be rejected with screen_changed.
{
  const realNow = Date.now
  let fakeNow = 1_700_000_020_000
  Date.now = () => fakeNow
  try {
    const d1 = 'e'.repeat(64)
    const d2 = 'f'.repeat(64)
    rememberPanelScreen(shortA, d1)
    const sentDigests = []
    await assert.rejects(
      () =>
        sendPanelKeySteadily({
          digest: d1,
          retry: true,
          alive: () => true,
          send: async ({ digest }) => {
            sentDigests.push(digest)
            throw new ApiError(409, 'screen_changed', 'screen changed')
          },
          look: async () => {
            fakeNow += 3000
            return { text: shortDiffCur, digest: d2 }
          },
        }),
      (e) => e instanceof ApiError && e.code === 'screen_changed',
    )
    assert.deepEqual(sentDigests, [d1], 'must NOT retry when cursor moved')
  } finally {
    Date.now = realNow
  }
}

// 4d. Countdown rose (new prompt redrawn): MUST still be rejected with screen_changed.
{
  const realNow = Date.now
  let fakeNow = 1_700_000_030_000
  Date.now = () => fakeNow
  try {
    const d1 = '1'.repeat(64)
    const d2 = '2'.repeat(64)
    rememberPanelScreen(shortA, d1)
    const sentDigests = []
    await assert.rejects(
      () =>
        sendPanelKeySteadily({
          digest: d1,
          retry: true,
          alive: () => true,
          send: async ({ digest }) => {
            sentDigests.push(digest)
            throw new ApiError(409, 'screen_changed', 'screen changed')
          },
          look: async () => {
            fakeNow += 3000
            return { text: shortRise, digest: d2 }
          },
        }),
      (e) => e instanceof ApiError && e.code === 'screen_changed',
    )
    assert.deepEqual(sentDigests, [d1], 'must NOT retry when countdown rose')
  } finally {
    Date.now = realNow
  }
}

// 4e. Non-Claude agent (retry=false): MUST refuse immediately without looking or retrying.
{
  const d1 = '3'.repeat(64)
  rememberPanelScreen(shortA, d1)
  let looked = false
  await assert.rejects(
    () =>
      sendPanelKeySteadily({
        digest: d1,
        retry: false,
        alive: () => true,
        send: async () => {
          throw new ApiError(409, 'screen_changed', 'screen changed')
        },
        look: async () => {
          looked = true
          return { text: shortB, digest: '4'.repeat(64) }
        },
      }),
    (e) => e instanceof ApiError && e.code === 'screen_changed',
  )
  assert.equal(looked, false, 'non-Claude agent must not retry on screen_changed')
}

// 4f. Countdown-like sentence outside the menu prompt area (command body above dashed rule,
//     plain terminal output, unmarked numbered list, or earlier numbered list before real menu)
//     MUST NOT be treated as a menu countdown by countsDown / steadySame.
{
  const cd126 = ' ⚠ Claude Code will automatically block this request in 1:26, to avoid holding up an unattended session'
  const cd123 = cd126.replace('1:26', '1:23')
  const nonMenuCases = [
    [
      'command_body_above_dashed_rule',
      [
        '────────────────────────────────────────',
        ' Bash command',
        '╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌',
        cd126,
        '╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌',
        ' Do you want to proceed?',
        ' ❯ 1. Yes',
        '   2. No',
      ].join('\n'),
    ],
    ['plain_output_no_menu', `$ cat log.txt\n${cd126}\n$ echo done`],
    ['unmarked_numbered_list', `${cd126}\n 1. first\n 2. second`],
    ['output_list_before_later_menu', `${cd126}\n 1. step one\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No`],
  ]
  for (const [name, a] of nonMenuCases) {
    const b = a.replace(cd126, cd123)
    assert.equal(countsDown(a), false, `${name}: countsDown must be false`)
    assert.equal(steadySame(a, 1000, b, 4000), false, `${name}: steadySame must be false`)
  }
  // Positive control: cursor on option 2 directly under the countdown sentence IS accepted.
  const sel2A = `${cd126}\n\n Do you want to proceed?\n   1. Yes\n ❯ 2. No`
  const sel2B = sel2A.replace('1:26', '1:23')
  assert.equal(countsDown(sel2A), true, 'cursor on option 2 should be recognized as countdown menu')
  assert.equal(steadySame(sel2A, 1000, sel2B, 4000), true, 'cursor on option 2 ticking down should pass steadySame')
}

// 5. Clipped Edit/Create/Overwrite file approval keeps diff lines in promptBody/lines
//    (NOT merged into promptNote), while still separating any countdown note.
{
  const clippedEdit = [
    ' main.go',
    ' 1 - before',
    ' 1 + after',
    ' Do you want to make this edit to main.go?',
    ' ❯ 1. Yes',
    '   2. No',
    ' ↑ 4 more lines',
  ].join('\n')
  const blk = promptBlock(clippedEdit)
  assert.ok(blk, 'clippedEdit: promptBlock expected non-null')
  assert.equal(blk.head, 'Edit file')
  assert.equal(blk.clipped, true)
  assert.equal(blk.commandClipped, true)
  assert.deepEqual(blk.lines, ['main.go', '1 - before', '1 + after'])
  assert.equal(blk.promptBody, 'main.go\n1 - before\n1 + after')
  assert.equal(blk.promptNote, undefined, 'clippedEdit must not move diff lines into promptNote')
  const parts = splitAskedBlock(blk)
  assert.deepEqual(parts.main, ['main.go', '1 - before', '1 + after'])
  assert.deepEqual(parts.notes, [])
  assert.equal(parts.commandClipped, true)

  const clippedEditWithCD = [
    ' main.go',
    ' 1 - before',
    ' 1 + after',
    ' ⚠ Claude Code will automatically block this request in 1:15, to avoid holding up an unattended session',
    '',
    ' Do you want to make this edit to main.go?',
    ' ❯ 1. Yes',
    '   2. No',
    ' ↑ 4 more lines',
  ].join('\n')
  const blkCD = promptBlock(clippedEditWithCD)
  assert.ok(blkCD, 'clippedEditWithCD: promptBlock expected non-null')
  assert.equal(blkCD.head, 'Edit file')
  assert.deepEqual(blkCD.lines, ['main.go', '1 - before', '1 + after'])
  assert.equal(blkCD.promptBody, 'main.go\n1 - before\n1 + after')
  assert.ok(blkCD.promptNote?.includes('will automatically block this request in 1:15'))
  assert.ok(!blkCD.promptNote?.includes('1 - before'), 'diff lines must stay out of promptNote')
}

console.log('panel countdown & parsecheck approval tests: all passed')
