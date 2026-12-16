import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import ts from 'typescript-api'

// Lightweight TS/TSX loader so we can test askScreen.ts, steadyReply.ts, and
// askCard.tsx directly under Node without a bundler.
const stubModules = new Map([
  ['../i18n', 'export const t = (k) => k; export const hasKey = (k) => k.startsWith("error."); export const formatList = (xs) => xs.join(", ");'],
  ['./i18n', 'export const t = (k) => k; export const hasKey = (k) => k.startsWith("error."); export const formatList = (xs) => xs.join(", ");'],
  ['./markdown', 'export const Markdown = () => null;'],
  ['./showTerminal', 'export const ShowTerminal = {};'],
  ['./askText', 'export const choiceText = (s) => ({ text: s }); export const lasting = () => undefined;'],
  ['./ownWords', 'export class Filled extends Error {}; export class MaybeSent extends Error {}; export class NotAsShown extends Error {}; export const ownOK = () => true; export const afterMoves = (e) => e; export const ownWords = async () => null; export const planChange = () => ({}); export const questionOwn = () => ({});'],
])

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (stubModules.has(specifier) && context.parentURL?.startsWith('file://')) {
      return { url: `stub:${encodeURIComponent(specifier)}`, shortCircuit: true }
    }
    if ((specifier.startsWith('./') || specifier.startsWith('../')) && context.parentURL?.startsWith('file://')) {
      const base = resolve(dirname(fileURLToPath(context.parentURL)), specifier)
      for (const ext of ['', '.ts', '.tsx']) {
        if (existsSync(base + ext)) {
          return { url: pathToFileURL(base + ext).href, shortCircuit: true }
        }
      }
    }
    return nextResolve(specifier, context)
  },
  load(url, context, nextLoad) {
    if (url.startsWith('stub:')) {
      const key = decodeURIComponent(url.slice(5))
      return { format: 'module', source: stubModules.get(key), shortCircuit: true }
    }
    if (url.startsWith('file://') && (url.endsWith('.ts') || url.endsWith('.tsx'))) {
      const src = readFileSync(fileURLToPath(url), 'utf8')
      const { outputText } = ts.transpileModule(src, {
        fileName: fileURLToPath(url),
        compilerOptions: {
          module: ts.ModuleKind.ESNext,
          target: ts.ScriptTarget.ES2022,
          jsx: ts.JsxEmit.ReactJSX,
        },
      })
      return { format: 'module', source: outputText, shortCircuit: true }
    }
    return nextLoad(url, context)
  },
})

const { readAskScreen, reviewAsDrawn } = await import('../src/terminal/askScreen.ts')
const { choices, promptBlock } = await import('../src/terminal/menu.ts')
const { readNoticeDialog } = await import('../src/terminal/noticeDialog.ts')
const { ApiError } = await import('../src/api.ts')
const { keepShown, steadily, withAlive } = await import('../src/terminal/steadyReply.ts')
const { askOn, askRefusalText, pickReview, pickWithEnter, screenCall, submitMulti, toggleTick } = await import('../src/terminal/askCard.tsx')

const failures = []
const run = async (name, fn) => {
  try {
    await fn()
  } catch (e) {
    failures.push(`${name}: ${e.message}`)
  }
}

// 1. Exact i42.png layout: Review your answers with │ gutter, multi-line wrapped
// Chinese questions, "↑ 1 more line", and NO "Ready to submit your answers?" line.
const i42Screen = [
  '←  ☒ 今晚范围  ☒ 可见变化  ✔ Submit  →',
  '',
  'Review your answers',
  '',
  '  │ ● 今晚的范围：窗口一前做整库备份（出问题停写、恢复整库、回滚到现版本，中断约',
  '  │   10-15 分钟，丢失备份后的写入但可补录），今晚做窗口一、二、三和窗口四到',
  '  │   pool/off（白名单只观察），不开',
  '  │   pool/on；动手前先用真实备份演练一遍，演练不过就顺延。这样可以吗？',
  '  │ → 可以，按这个范围（推荐）',
  '  │ ● 以下变化写死在这一版代码里，部署后普通用户会看到：金额改美元显示（7.3）；下',
  '  │   线钱包、兑换、订阅、Midjourney、Playground、数据看板页面；模型价格接口要求登',
  '  │   录；Ops 成员不能再改管理员发的密钥；第三阶段起「改账号分组」停用；协议转换对',
  '  │   少数异常请求的报错变化。怎么处理？',
  '  │ → 接受，照常上线',
  '  ↑ 1 more line',
  '❯ 1. Submit answers',
  '  2. Cancel',
].join('\n')

await run('i42Screen', () => {
  const r1 = readAskScreen(i42Screen)
  assert.equal(r1.kind, 'review', `expected review for i42Screen, got ${r1.kind}`)
  assert.equal(r1.incomplete, false)
  assert.equal(r1.answers.length, 2)
  assert.equal(
    r1.answers[0].question,
    '今晚的范围：窗口一前做整库备份（出问题停写、恢复整库、回滚到现版本，中断约10-15 分钟，丢失备份后的写入但可补录），今晚做窗口一、二、三和窗口四到pool/off（白名单只观察），不开pool/on；动手前先用真实备份演练一遍，演练不过就顺延。这样可以吗？',
  )
  assert.equal(r1.answers[0].answer, '可以，按这个范围（推荐）')
  assert.equal(
    r1.answers[1].question,
    '以下变化写死在这一版代码里，部署后普通用户会看到：金额改美元显示（7.3）；下线钱包、兑换、订阅、Midjourney、Playground、数据看板页面；模型价格接口要求登录；Ops 成员不能再改管理员发的密钥；第三阶段起「改账号分组」停用；协议转换对少数异常请求的报错变化。怎么处理？',
  )
  assert.equal(r1.answers[1].answer, '接受，照常上线')
  assert.deepEqual(
    r1.options.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor })),
    [
      { n: 1, label: 'Submit answers', cursor: true },
      { n: 2, label: 'Cancel', cursor: false },
    ],
  )
  assert.equal(reviewAsDrawn(r1), true)
})

// 2. Real Claude Code 2.1.330 review screen (askreal42-2.1.330-review.txt):
// notice │ on ● lines and indented → without │ on answer lines.
await run('real21330Review', () => {
  const real330 = [
    '▎ risky actions and prompt injection before executing, runs the ones it assesses as lower-risk, and',
    '▎ blocks the rest.',
    '▎ https://code.claude.com/docs/en/permission-modes',
    '',
    '❯ plan tonight',
    '',
    '──────────────────────────────────────────────────────────────────────────────────────────────────────',
    '←  ☒ 今晚范围  ☒ 可见变化  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    ' │ ● 今晚的范围：窗口一前做整库备份（出问题停写、恢复整库、回滚到现版本，中断约 10-15',
    ' │   分钟，丢失备份后的写入但可补录），今晚做窗口一、二、三和窗口四到 pool/off（白名单只观察），不开',
    ' │   pool/on；动手前先用真实备份演练一遍，演练不过就顺延。这样可以吗？',
    '   → 可以，按这个范围（推荐）',
    ' │ ● 以下变化写死在这一版代码里，部署后普通用户会看到：金额改美元显示（7.3）；下线钱包、兑换、订阅、Mi',
    ' │   djourney、Playground、数据看板页面；模型价格接口要求登录；Ops 成员不能再改管理员发的密钥；第三阶',
    ' │   段起「改账号分组」停用；协议转换对少数异常请求的报错变化。怎么处理？',
    '   → 接受，照常上线',
    '',
    '❯ 1. Submit answers',
    '  2. Cancel',
  ].join('\n')
  const r = readAskScreen(real330)
  assert.equal(r.kind, 'review', `expected review for real 2.1.330 screen, got ${r.kind}`)
  assert.equal(r.answers.length, 2)
  assert.equal(r.answers[0].answer, '可以，按这个范围（推荐）')
  assert.equal(r.answers[1].answer, '接受，照常上线')
  assert.equal(reviewAsDrawn(r), true)
})

// 3. Review screen with known Claude Code footer hints (including wrap right after "·")
await run('reviewWithKnownHints', () => {
  const r2 = readAskScreen(i42Screen + '\n\nEnter to select · ↑/↓ to navigate · Esc to cancel')
  assert.equal(r2.kind, 'review')
  assert.equal(r2.answers.length, 2)
  assert.equal(reviewAsDrawn(r2), true)

  const r3 = readAskScreen(i42Screen + '\n\nEnter to select · Tab/Arrow keys to navigate ·\nEsc to cancel')
  assert.equal(r3.kind, 'review', `wrapped footer ending with · must parse as review, got ${r3.kind}`)

  const r3b = readAskScreen(i42Screen + '\n\nEnter to select · Tab/Arrow keys to navigate\n· Esc to cancel')
  assert.equal(r3b.kind, 'review', `wrapped footer starting with · must parse as review, got ${r3b.kind}`)

  const r4 = readAskScreen(i42Screen + '\n\nEnter to confirm · Tab to switch questions · n to add notes · Esc to cancel')
  assert.equal(r4.kind, 'review')
})

// 4. Classic review screen with "Ready to submit your answers?" and no │ gutter
await run('classicReview', () => {
  const classicReview = [
    '←  ☒ Database  ☒ Features  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    '  ● Which database?',
    '    → SQLite',
    '  ● Which features?',
    '    → Search, Export',
    '',
    'Ready to submit your answers?',
    '❯ 1. Submit answers',
    '  2. Cancel',
    'Esc to cancel',
  ].join('\n')
  const r4 = readAskScreen(classicReview)
  assert.equal(r4.kind, 'review')
  assert.deepEqual(r4.answers, [
    { question: 'Which database?', answer: 'SQLite' },
    { question: 'Which features?', answer: 'Search, Export' },
  ])
  assert.equal(reviewAsDrawn(r4), true)
})

// 5. Incomplete review (no answers yet)
await run('incompleteReview', () => {
  const incompleteReview = [
    '←  ☐ Scope  ☐ Style  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    'You have not answered all questions',
    '',
    'Ready to submit your answers?',
    '❯ 1. Submit answers',
    '  2. Cancel',
  ].join('\n')
  const r5 = readAskScreen(incompleteReview)
  assert.equal(r5.kind, 'review')
  assert.equal(r5.incomplete, true)
  assert.equal(reviewAsDrawn(r5), true)
})

// 6. Multi-line wrapped answer in review
await run('wrappedAnswerReview', () => {
  const wrappedAnswerReview = [
    '←  ☒ Plan  ☒ Notes  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    '  │ ● Which deployment window',
    '  │   should we use?',
    '  │ → Window 1 with full backup',
    '  │   and dry run first',
    '❯ 1. Submit answers',
    '  2. Cancel',
  ].join('\n')
  const r6 = readAskScreen(wrappedAnswerReview)
  assert.equal(r6.kind, 'review')
  assert.deepEqual(r6.answers, [
    { question: 'Which deployment window should we use?', answer: 'Window 1 with full backup and dry run first' },
  ])
})

// 7. New multi-question screen when an OLD "Review your answers" is still in scrollback above it
await run('newQuestionAfterOldReview', () => {
  const newQuestionAfterOldReview = [
    'Review your answers',
    '  ● Earlier question?',
    '  → Yes',
    '────────────────────────────────',
    '←  ☐ 今晚范围  ☐ 可见变化  ✔ Submit  →',
    '',
    '  │ 今晚的范围：窗口一前做整库备份？',
    '❯ 1. 可以，按这个范围（推荐）',
    '     先做备份再执行',
    '  2. 改范围',
    '  3. Type something.',
    '────────────────────────────────',
    '  4. Chat about this',
    '',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const r7 = readAskScreen(newQuestionAfterOldReview)
  assert.equal(r7.kind, 'question', `expected question after old review, got ${r7.kind}`)
  assert.deepEqual(r7.tabs, [
    { label: '今晚范围', answered: false },
    { label: '可见变化', answered: false },
  ])
  assert.equal(r7.question, '今晚的范围：窗口一前做整库备份？')
  assert.equal(r7.options.length, 3)
  assert.equal(r7.own, 3)
})

// 8. Multi-question with single-space separated tabs and ☑ / ✓ glyphs + scroll indicator
await run('singleSpaceTabs', () => {
  const singleSpaceTabs = [
    '← ☑ Scope ☐ Style ✓ Submit →',
    '',
    'Which style?',
    '↑ 1 more line',
    '❯ 1. Minimal',
    '  2. Detailed',
    '  3. Type something.',
    '  4. Chat about this',
    'Enter to select · Tab/Arrow keys to navigate · Esc to cancel',
  ].join('\n')
  const r8 = readAskScreen(singleSpaceTabs)
  assert.equal(r8.kind, 'question', `expected question for single-space tabs, got ${r8.kind}`)
  assert.deepEqual(r8.tabs, [
    { label: 'Scope', answered: true },
    { label: 'Style', answered: false },
  ])
  assert.equal(r8.question, 'Which style?')
  assert.equal(r8.options.length, 3)
  assert.equal(r8.own, 3)
})

// 9. False positive guard: prose mentioning "Review your answers" above an unrelated numbered menu
await run('falseReview', () => {
  const falseReview = [
    'Review your answers',
    'Please pick a file to edit:',
    '❯ 1. main.go',
    '  2. server.go',
  ].join('\n')
  assert.equal(readAskScreen(falseReview).kind, 'unknown')
})

// 10. Review screen with cursor moved to option 2 (Cancel)
await run('reviewCursor2', () => {
  const i42Cursor2 = i42Screen.replace('❯ 1. Submit answers\n  2. Cancel', '  1. Submit answers\n❯ 2. Cancel')
  const r10 = readAskScreen(i42Cursor2)
  assert.equal(r10.kind, 'review')
  assert.equal(r10.options[0].cursor, false)
  assert.equal(r10.options[1].cursor, true)
})

// --- FIX1 Review Tests ---

// 11. [FIX1 #1] Stale incomplete old review + divider rule + Bash permission prompt (repro/stale.txt)
await run('fix1-1-staleReviewBeforePermission', () => {
  const stale = [
    '←  ☒ Database  ☒ Features  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    ' │ ● Earlier question?',
    '   → Yes',
    '',
    '────────────────────────────────────────────────────────────',
    ' Bash command',
    '',
    '   rm important.txt',
    '   Remove a file',
    '',
    ' Do you want to proceed?',
    ' ❯ 1. Yes',
    '   2. No',
    '',
    ' Esc to cancel',
  ].join('\n')
  assert.equal(readAskScreen(stale).kind, 'unknown', `stale.txt must be unknown, got ${readAskScreen(stale).kind}`)

  // Even if the subsequent menu happens to be Submit answers / Cancel, a divider
  // or non-summary dialog text in the summary region must disqualify it.
  const staleSubmit = [
    '←  ☒ Database  ☒ Features  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    ' │ ● Earlier question?',
    '   → Yes',
    '',
    'Unrelated confirmation dialog',
    '❯ 1. Submit answers',
    '  2. Cancel',
  ].join('\n')
  assert.equal(readAskScreen(staleSubmit).kind, 'unknown')
})

// 12. [FIX1 #2] Reject unknown footer hint text (repro/hint.txt + navigate command history)
await run('fix1-2-strictFooterHints', () => {
  const badConfirmHint = [
    '←  ☒ A  ☒ B  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    ' │ ● Q one?',
    '   → Yes',
    '',
    '❯ 1. Submit answers',
    '  2. Cancel',
    '',
    'Enter to confirm deletion of the production database',
  ].join('\n')
  assert.equal(readAskScreen(badConfirmHint).kind, 'unknown', 'arbitrary Enter to confirm text must be rejected')

  const badNavHint = [
    '←  ☒ A  ☒ B  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    ' │ ● Q one?',
    '   → Yes',
    '',
    '❯ 1. Submit answers',
    '  2. Cancel',
    '',
    '↑/↓ to navigate command history',
  ].join('\n')
  assert.equal(readAskScreen(badNavHint).kind, 'unknown', 'arbitrary navigate text must be rejected')
})

// 13. [FIX1 #3] pickReview must verify answers and options stay identical across steps
await run('fix1-3-pickReviewChecksAnswersUnchanged', async () => {
  const reviewA1 = [
    '←  ☒ Scope  ☒ Risk  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    ' │ ● Deploy tonight?',
    '   → Dry run only',
    '',
    '❯ 1. Submit answers',
    '  2. Cancel',
  ].join('\n')
  // Different review page (different answer!) with cursor already on 2
  const reviewB2 = [
    '←  ☒ Scope  ☒ Risk  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    ' │ ● Deploy tonight?',
    '   → Drop production database',
    '',
    '  1. Submit answers',
    '❯ 2. Cancel',
  ].join('\n')

  const sent = []
  let current = { text: reviewA1, digest: 'd1' }
  const target = {
    key: 'test',
    agent: 'claude',
    screen: async () => current,
    reply: async (b) => {
      sent.push(b.keys)
      // Simulate review page swapping to a different review after "down"
      if (b.keys?.includes('down')) current = { text: reviewB2, digest: 'd2' }
    },
  }
  await assert.rejects(() => pickReview(target, current, 2), 'pickReview must reject when review answers changed')
  assert.deepEqual(sent, [['down']], `must not send enter after answers changed, sent=${JSON.stringify(sent)}`)
})

// 14. [FIX1 #4] steadily and withAlive must check alive() before the first send
await run('fix1-4-aliveCheckedBeforeFirstSend', async () => {
  let calls = 0
  await assert.rejects(
    () =>
      steadily(
        async () => {
          calls++
        },
        async () => ({ text: '', digest: 'x' }),
        { digest: 'd0' },
        () => false,
      ),
    'steadily must reject when alive() is false before first send',
  )
  assert.equal(calls, 0, 'send must not be called when alive() is false')

  // retry=false (used by non-Claude agents and once:true) must still send once when alive,
  // and must NOT retry on screen_changed.
  let nonClaudeCalls = 0
  const cdText = '⚠ Claude Code will automatically deny this request in 1:57, to avoid blocking progress on an unattended session\n❯ 1. Yes\n  2. No'
  keepShown({ text: cdText, digest: 'cd1' })
  await assert.rejects(
    () =>
      steadily(
        async () => {
          nonClaudeCalls++
          throw new ApiError(409, 'screen_changed', 'changed')
        },
        async () => ({ text: cdText.replace('1:57', '1:56'), digest: 'cd2' }),
        { digest: 'cd1' },
        () => true,
        false,
      ),
  )
  assert.equal(nonClaudeCalls, 1, 'retry=false should send once and not retry')

  // Multi-step pickReview: if card becomes unmounted/inactive after "down", "enter" must NOT be sent.
  const review1 = [
    '←  ☒ A  ☒ B  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    ' │ ● Proceed?',
    '   → Yes',
    '',
    '❯ 1. Submit answers',
    '  2. Cancel',
  ].join('\n')
  const review2 = review1.replace('❯ 1. Submit answers\n  2. Cancel', '  1. Submit answers\n❯ 2. Cancel')
  let alive = true
  const keysSent = []
  let scr = { text: review1, digest: 'r1' }
  const rawTarget = {
    key: 'test2',
    agent: 'claude',
    screen: async () => scr,
    reply: async ({ alive: a, ...b }) =>
      steadily(
        async () => {
          keysSent.push(b.keys)
          if (b.keys?.includes('down')) {
            scr = { text: review2, digest: 'r2' }
            alive = false // Card disappears before Enter!
          }
        },
        async () => scr,
        b,
        a,
      ),
  }
  await assert.rejects(() => pickReview(withAlive(rawTarget, () => alive), scr, 2))
  assert.deepEqual(keysSent, [['down']], `must not send enter after alive becomes false, sent=${JSON.stringify(keysSent)}`)
})

// 15. [FIX1 #5] wrappedLabel in askOn must match remaining text against option description
await run('fix1-5-wrappedLabelStrictDescription', () => {
  const dangerousScreen = readAskScreen(
    [
      '☐ Action',
      '',
      'What should we do?',
      '❯ 1. Keep',
      '     files and delete backups',
      '  2. Abort',
      '  3. Type something.',
      '────────────────────────────────',
      '  4. Chat about this',
      '',
      'Enter to select · ↑/↓ to navigate · Esc to cancel',
    ].join('\n'),
  )
  assert.equal(dangerousScreen.kind, 'question')

  // Log says "Keep files" with no description -> MUST NOT match "Keep" + "files and delete backups"!
  const callNoDesc = {
    id: 'c1',
    name: 'AskUserQuestion',
    asks: [{ question: 'What should we do?', options: [{ label: 'Keep files' }, { label: 'Abort' }] }],
  }
  assert.equal(askOn(callNoDesc, dangerousScreen), -1, 'wrappedLabel must reject unmatched trailing text when log has no description')

  // Log says "Keep files" with a DIFFERENT description -> MUST NOT match!
  const callDiffDesc = {
    id: 'c2',
    name: 'AskUserQuestion',
    asks: [
      {
        question: 'What should we do?',
        options: [{ label: 'Keep files', description: 'Leave everything untouched' }, { label: 'Abort' }],
      },
    ],
  }
  assert.equal(askOn(callDiffDesc, dangerousScreen), -1, 'wrappedLabel must reject mismatched description')

  // Genuine wrapped label whose description begins on a new screen row -> MUST match!
  const genuineScreen = readAskScreen(
    [
      '☐ Action',
      '',
      'What should we do?',
      '❯ 1. Keep all existing',
      '     files in repository',
      '     Preserve everything untouched',
      '  2. Abort',
      '  3. Type something.',
      '──────────────────────────',
      '  4. Chat about this',
      '',
      'Enter to select · ↑/↓ to navigate · Esc to cancel',
    ].join('\n'),
  )
  const callGenuine = {
    id: 'c3',
    name: 'AskUserQuestion',
    asks: [
      {
        question: 'What should we do?',
        options: [
          { label: 'Keep all existing files in repository', description: 'Preserve everything untouched' },
          { label: 'Abort' },
        ],
      },
    ],
  }
  assert.equal(askOn(callGenuine, genuineScreen), 0, 'genuine wrapped label with matching description should match')

  // Mid-line split (label tail and description sharing one screen row) -> MUST NOT match!
  const midLineScreen = readAskScreen(
    [
      '☐ Action',
      '',
      'What should we do?',
      '❯ 1. Keep all existing',
      '     files in repository Preserve everything untouched',
      '  2. Abort',
      '  3. Type something.',
      '────────────────────────────────────────────────────────────',
      '  4. Chat about this',
      '',
      'Enter to select · ↑/↓ to navigate · Esc to cancel',
    ].join('\n'),
  )
  assert.equal(askOn(callGenuine, midLineScreen), -1, 'label and description sharing one screen row must not match')
})

// 16. [FIX1 #6] tabLine must not match ☑ inside question body and must not split "Color ✔ dark"
await run('fix1-6-tabLineBodyAndCheckmarkInLabel', () => {
  const checkboxInBody = [
    '────────────────────────────────────────',
    '←  ☐ Scope  ☐ Confirm  ✔ Submit  →',
    '',
    'We will deploy tonight:',
    '☑ Is this acceptable?',
    '',
    '❯ 1. Yes',
    '  2. No',
    '  3. Type something.',
    '────────────────────────────────────────',
    '  Chat about this',
    '',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const rBody = readAskScreen(checkboxInBody)
  assert.equal(rBody.kind, 'question')
  assert.deepEqual(rBody.tabs, [
    { label: 'Scope', answered: false },
    { label: 'Confirm', answered: false },
  ])
  assert.equal(rBody.question, 'We will deploy tonight: ☑ Is this acceptable?')

  const checkInTabLabel = [
    '────────────────────────────────────────',
    '←  ☐ Color ✔ dark  ☐ Size  ✔ Submit  →',
    '',
    'Pick a theme?',
    '❯ 1. Dark',
    '  2. Light',
    '  3. Type something.',
    '────────────────────────────────────────',
    '  Chat about this',
    '',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const rTab = readAskScreen(checkInTabLabel)
  assert.equal(rTab.kind, 'question')
  assert.deepEqual(rTab.tabs, [
    { label: 'Color ✔ dark', answered: false },
    { label: 'Size', answered: false },
  ])
})

// 17. [FIX1 #7 optional] Normal question literally titled "Review your answers" (repro/titled.txt)
await run('fix1-7-questionTitledReviewYourAnswers', () => {
  const titled = [
    '────────────────────────────────────────',
    '←  ☐ Check  ☐ Next  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    '❯ 1. Yes',
    '  2. No',
    '  3. Type something.',
    '────────────────────────────────────────',
    '  Chat about this',
    '',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const r = readAskScreen(titled)
  assert.equal(r.kind, 'question', `titled.txt should parse as question, got ${r.kind}`)
  assert.equal(r.question, 'Review your answers')
  assert.deepEqual(r.tabs, [
    { label: 'Check', answered: false },
    { label: 'Next', answered: false },
  ])
  assert.equal(r.options.length, 3)
  assert.equal(r.own, 3)
})

// 18. [FIX3 #1] Footer wrapped right after "·" (repro/c1-wrapdot.txt)
await run('fix3-1-wrapAfterDot', () => {
  const wrapDot = [
    '←  ☒ A  ☒ B  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    ' │ ● Q one?',
    '   → Yes',
    '',
    '❯ 1. Submit answers',
    '  2. Cancel',
    '',
    'Enter to select · Tab/Arrow keys to navigate ·',
    'Esc to cancel',
  ].join('\n')
  const r = readAskScreen(wrapDot)
  assert.equal(r.kind, 'review', `c1-wrapdot.txt must parse as review, got ${r.kind}`)
  assert.equal(r.answers.length, 1)
})

// 19. [FIX3 #2] Plan screen with ctrl+g plan file path (with and without spaces)
await run('fix3-2-planFilePathWithSpaces', () => {
  const makePlan = (path) =>
    [
      'Ready to code?',
      '',
      'Would you like to proceed?',
      '❯ 1. Yes, clear context and auto-accept edits',
      '  2. Yes, auto-accept edits',
      '  3. Yes, manually approve edits',
      '  4. Tell Claude what to change',
      '',
      `ctrl+g to edit in Vim · ${path}`,
    ].join('\n')

  const rNoSpace = readAskScreen(makePlan('~/.claude/plans/example.md'))
  assert.equal(rNoSpace.kind, 'plan', `plan path without spaces must parse as plan, got ${rNoSpace.kind}`)
  assert.equal(rNoSpace.options.length, 4)

  const rWithSpace = readAskScreen(makePlan('/home/My Name/.claude/plans/example.md'))
  assert.equal(rWithSpace.kind, 'plan', `plan path with spaces must parse as plan, got ${rWithSpace.kind}`)
  assert.equal(rWithSpace.options.length, 4)
})

// 20. [FIX3 #3] Two tab bars in scrollback with no divider rule between them (repro/c3-oldtabs.txt)
await run('fix3-3-latestTabBarWithoutDivider', () => {
  const oldTabs = [
    '←  ☒ Old  ☒ Earlier  ✔ Submit  →',
    'Review your answers',
    '  ● Old question?',
    '    → Old answer',
    '←  ☐ New  ☐ Next  ✔ Submit  →',
    'New question?',
    '❯ 1. Yes',
    '  2. No',
    '  3. Type something.',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const r = readAskScreen(oldTabs)
  assert.equal(r.kind, 'question', `c3-oldtabs.txt must parse as question, got ${r.kind}`)
  assert.deepEqual(r.tabs, [
    { label: 'New', answered: false },
    { label: 'Next', answered: false },
  ])
  assert.equal(r.question, 'New question?')
})

// 21. [FIX4 #1] Standalone "☐ ..." line inside question body must not hijack multi-tab bar (repro/d1-bodybox.txt)
await run('fix4-1-uncheckedBoxInQuestionBody', () => {
  const bodyBox = [
    '────────────────────────────────────────',
    '←  ☐ Plan  ☐ Next  ✔ Submit  →',
    '',
    'Which items should ship tonight?',
    '☐ Billing page',
    '  the rest waits',
    '',
    '❯ 1. Yes',
    '  2. No',
    '  3. Type something.',
    '────────────────────────────────────────',
    '  Chat about this',
    '',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const r = readAskScreen(bodyBox)
  assert.equal(r.kind, 'question', `d1-bodybox.txt must parse as question, got ${r.kind}`)
  assert.deepEqual(r.tabs, [
    { label: 'Plan', answered: false },
    { label: 'Next', answered: false },
  ])
  assert.equal(r.question, 'Which items should ship tonight? ☐ Billing page the rest waits')

  // A real lone question separated by a divider rule from an older multi-tab dialog stays lone.
  const loneAfterRule = [
    '←  ☒ OldA  ☒ OldB  ✔ Submit  →',
    '────────────────────────────────────────',
    '☐ Solo',
    '',
    'Ship this single change?',
    '❯ 1. Yes',
    '  2. No',
    '  3. Type something.',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const rSolo = readAskScreen(loneAfterRule)
  assert.equal(rSolo.kind, 'question')
  assert.deepEqual(rSolo.tabs, [])
  assert.equal(rSolo.question, 'Ship this single change?')
})

const R = '────────────────────────────────────────────────────────────'
// 22. [review E] The dialog's tab bar is the one right under a rule. A real lone question (Claude Code 2.1.330,
// captured 11-24): its "☐ Ship" header under the rule, a "☐ …" line in its words kept as words; a lone question
// after an old review with no rule between (the latest tab line, as before); the same with the rule.
await run('reviewE-tabBarUnderRule', () => {
  const real = ['❯ plan tonight', 'RULE', ' ☐ Ship', '', 'Which items ship tonight?', '', '❯ 1. Billing page', '     the rest waits', '  2. Nothing', '     wait a day', '  3. Type something.', 'RULE', '  4. Chat about this', '', 'Enter to select · ↑/↓ to navigate · Esc to cancel']
  const r1 = readAskScreen(real.map((l) => (l === 'RULE' ? R : l)).join('\n'))
  assert.equal(r1.kind, 'question')
  assert.deepEqual(r1.tabs, [])
  assert.equal(r1.question, 'Which items ship tonight?')
  const body = ['RULE', '☐ Ship', '', 'Which items ship tonight?', '☐ Billing page', '  the rest waits', '', '❯ 1. Yes', '  2. No', '  3. Type something.', 'RULE', '  Chat about this', '', 'Enter to select · ↑/↓ to navigate · Esc to cancel']
  const r2 = readAskScreen(body.map((l) => (l === 'RULE' ? R : l)).join('\n'))
  assert.equal(r2.kind, 'question')
  assert.deepEqual(r2.tabs, [])
  assert.ok(r2.question.startsWith('Which items ship tonight?'), r2.question)
  const after = ['←  ☒ Old  ☒ Earlier  ✔ Submit  →', 'Review your answers', '  ● Old question?', '    → Old answer', 'RULE?', '☐ New', '', 'Single question?', '❯ 1. Yes', '  2. No', '  3. Type something.', 'Enter to select · ↑/↓ to navigate · Esc to cancel']
  for (const withRule of [false, true]) {
    const r3 = readAskScreen(after.flatMap((l) => (l === 'RULE?' ? (withRule ? [R] : []) : [l])).join('\n'))
    assert.equal(r3.kind, 'question', String(withRule))
    assert.deepEqual(r3.tabs, [], String(withRule))
    assert.equal(r3.question, 'Single question?', String(withRule))
  }
})

await run('reviewF-barOfSeveralAlwaysLatest', () => {
  // The rule over the bar scrolled off; a "☐" line in the question's words.
  const cut = ['←  ☐ Plan  ☐ Next  ✔ Submit  →', '', 'Which items should ship tonight?', '☐ Billing page', '  the rest waits', '', '❯ 1. Yes', '  2. No', '  3. Type something.', 'Enter to select · ↑/↓ to navigate · Esc to cancel']
  const r1 = readAskScreen(cut.join('\n'))
  assert.equal(r1.kind, 'question')
  assert.deepEqual(r1.tabs.map((t) => t.label), ['Plan', 'Next'])
  assert.ok(r1.question.startsWith('Which items should ship tonight?'), r1.question)
  // An old bar under its rule, a newer one with none over it: the newer.
  const two = [R, '←  ☒ Old  ☒ Earlier  ✔ Submit  →', 'Review your answers', '  ● Old question?', '    → Old answer', '←  ☐ New  ☐ Next  ✔ Submit  →', 'New question?', '❯ 1. Yes', '  2. No', '  3. Type something.', 'Enter to select · ↑/↓ to navigate · Esc to cancel']
  const r2 = readAskScreen(two.join('\n'))
  assert.equal(r2.kind, 'question')
  assert.deepEqual(r2.tabs.map((t) => t.label), ['New', 'Next'])
  assert.equal(r2.question, 'New question?')
})

await run('reviewG-questionWordsLikeHintsOrBars', () => {
  const tail = ['Keep the rest unchanged?', '', '❯ 1. Yes', '  2. No', '  3. Type something.', 'Enter to select · ↑/↓ to navigate · Esc to cancel']
  // Key-hint words in the question, a "☐" line under them.
  const hinted = [R, '←  ☐ Copy  ☐ Next  ✔ Submit  →', '', 'Should "Enter to select" be shown on these pages?', '☐ Billing page', ...tail]
  // A line of the question that looks like a bar of one.
  const barlike = [R, '←  ☐ Copy  ☐ Next  ✔ Submit  →', '', 'Should the mockup contain this label?', '☐ Billing  ✔ Submit', ...tail]
  for (const [name, screen, first] of [['hinted', hinted, 'Should "Enter to select"'], ['barlike', barlike, 'Should the mockup']]) {
    const r = readAskScreen(screen.join('\n'))
    assert.equal(r.kind, 'question', name)
    assert.deepEqual(r.tabs.map((t) => t.label), ['Copy', 'Next'], name)
    assert.ok(r.question.startsWith(first) && r.question.endsWith('Keep the rest unchanged?'), `${name}: ${r.question}`)
  }
})

await run('reviewH-barInAChoicesDescription', () => {
  const screen = [R, '☐ Style', '', 'Which navigation style should we use?', '', '❯ 1. Checkbox tabs', '     ←  ☐ A  ☐ B  ✔ Submit  →', '  2. Plain tabs', '     No checkbox prefix', '  3. Type something.', R, '  4. Chat about this', '', 'Enter to select · ↑/↓ to navigate · Esc to cancel']
  const r = readAskScreen(screen.join('\n'))
  assert.equal(r.kind, 'question')
  assert.deepEqual(r.tabs, [])
  assert.equal(r.question, 'Which navigation style should we use?')
  assert.deepEqual(r.options.map((o) => o.label), ['Checkbox tabs', 'Plain tabs', 'Type something.'])
  assert.equal(r.options[0].desc, '←  ☐ A  ☐ B  ✔ Submit  →')
})

// 23. Narrow scrolled Claude Code 2.1.333 capture (herdr 71 cols, header + question +
// options 3 & 4 scrolled off; only options 1 and ↓ 2 visible above divider + 5. Chat about this + ↑ 7 more lines).
const narrow333Term = [
  '',
  '❯ 1. 接口 + 缓存兜底 (Recommended)',
  '     主机上运行一段固定脚本，请求额度接口，每分钟最多一次，请求失败时退',
  '     回读缓存，并标明数据时间。主机上运行一段固定脚本，请求额度接口，每',
  '     分钟最多一次，请求失败时退回读缓存，并标明数据时间。主机上运行一段',
  '     固定脚本，请求额度接口，每分钟最多一次，请求失败时退回读缓存，并标',
  '     明数据时间。',
  '↓ 2. 只读缓存',
  '     只读缓存并显示更新时间',
  '───────────────────────────────────────────────────────────────────────',
  '  5. Chat about this',
  ' ↑ 7 more lines',
  'Enter to select · ↑/↓ to navigate · Esc to cancel',
].join('\n')

const narrow333Call = {
  id: 'toolu_mock0008',
  name: 'AskUserQuestion',
  asks: [
    {
      header: '额度来源',
      question:
        'Corral 要去掉对 cc-statusline 的依赖，自己获取 5 小时和周额度，用哪个来源？已查明：Claude Code 自己的日志里没有额度；它有额度缓存，但只在打开面板这类操作时更新（今天上午之后就没再变过，已超过 2 小时）。要拿到实时数据，只能调用内部用的额度接口，这需要用到主机上的登录令牌。',
      multi: false,
      options: [
        {
          label: '接口 + 缓存兜底 (Recommended)',
          description:
            '主机上运行一段固定脚本，请求额度接口，每分钟最多一次，请求失败时退回读缓存，并标明数据时间。主机上运行一段固定脚本，请求额度接口，每分钟最多一次，请求失败时退回读缓存，并标明数据时间。主机上运行一段固定脚本，请求额度接口，每分钟最多一次，请求失败时退回读缓存，并标明数据时间。',
        },
        { label: '只读缓存', description: '只读缓存并显示更新时间' },
        { label: '先不改', description: '这批先按现状上线' },
      ],
    },
  ],
}

await run('narrow333-parseAndMatchLog', () => {
  const s = readAskScreen(narrow333Term)
  assert.equal(s.kind, 'question', `expected question for narrow 2.1.333 screen, got ${s.kind}`)
  assert.equal(s.partial, true, 'scrolled narrow screen must be marked partial')
  assert.equal(s.question, '')
  assert.deepEqual(
    s.options.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor })),
    [
      { n: 1, label: '接口 + 缓存兜底 (Recommended)', cursor: true },
      { n: 2, label: '只读缓存', cursor: false },
    ],
  )
  assert.equal(askOn(narrow333Call, s), 0, 'narrow 2.1.333 screen must match unfinished log AskUserQuestion')
  assert.equal(screenCall(s), undefined, 'partial scrolled screen must not fabricate a screenCall without the log')

  // Truncated option description on narrow pane must still match by label.
  const truncDesc = narrow333Term.replace('     只读缓存并显示更新时间', '     只读缓存并显…')
  const sTrunc = readAskScreen(truncDesc)
  assert.equal(sTrunc.kind, 'question')
  assert.equal(askOn(narrow333Call, sTrunc), 0, 'truncated option description must still match by label')
})

await run('narrow333-mismatchRejected', () => {
  const s = readAskScreen(narrow333Term)
  assert.equal(s.kind, 'question')

  // Exposed option labels do not match the log question -> must NOT recognize.
  const wrongCall = {
    id: 'toolu_other',
    name: 'AskUserQuestion',
    asks: [
      {
        header: '额度来源',
        question: '换一个完全不同的问题？',
        multi: false,
        options: [
          { label: '方案 A', description: '说明 A' },
          { label: '方案 B', description: '说明 B' },
          { label: '方案 C', description: '说明 C' },
        ],
      },
    ],
  }
  assert.equal(askOn(wrongCall, s), -1, 'mismatched option labels must not match')

  // Swapped option order -> must NOT recognize.
  const swappedCall = {
    id: 'toolu_swapped',
    name: 'AskUserQuestion',
    asks: [
      {
        header: '额度来源',
        question: narrow333Call.asks[0].question,
        multi: false,
        options: [narrow333Call.asks[0].options[1], narrow333Call.asks[0].options[0], narrow333Call.asks[0].options[2]],
      },
    ],
  }
  assert.equal(askOn(swappedCall, s), -1, 'swapped option numbers/labels must not match')
})

await run('narrow333-multiQuestionDisambiguation', () => {
  const s = readAskScreen(narrow333Term)
  assert.equal(s.kind, 'question')

  // Multi-question call where only Q2 (index 1) has matching option labels -> returns 1.
  const multiUnique = {
    id: 'toolu_multi_unique',
    name: 'AskUserQuestion',
    asks: [
      {
        header: '部署窗口',
        question: '什么时候上线？',
        multi: false,
        options: [
          { label: '今晚', description: '立即发布' },
          { label: '明天', description: '延后一天' },
        ],
      },
      narrow333Call.asks[0],
    ],
  }
  assert.equal(askOn(multiUnique, s), 1, 'multi-question scrolled screen must identify unique matching question index 1')

  // Multi-question call where two questions share the visible options 1 & 2 (labels AND descriptions) -> ambiguous -> returns -1.
  const multiAmbiguous = {
    id: 'toolu_multi_ambig',
    name: 'AskUserQuestion',
    asks: [
      narrow333Call.asks[0],
      {
        header: '备份来源',
        question: '另一个问题也有相同前两项？',
        multi: false,
        options: [
          narrow333Call.asks[0].options[0],
          narrow333Call.asks[0].options[1],
          { label: '完全关闭', description: '第三项不同但滚在画面外' },
        ],
      },
    ],
  }
  assert.equal(askOn(multiAmbiguous, s), -1, 'ambiguous multi-question scrolled screen must fall back to terminal (-1)')

  // Multi-question call where Q2 has the same labels but different visible descriptions -> uniquely matches Q1 (index 0).
  const multiDiffDesc = {
    id: 'toolu_multi_diff_desc',
    name: 'AskUserQuestion',
    asks: [
      narrow333Call.asks[0],
      {
        header: '备份来源',
        question: '另一个问题有不同说明？',
        multi: false,
        options: [
          { label: '接口 + 缓存兜底 (Recommended)', description: '别的说明' },
          { label: '只读缓存', description: '别的说明' },
          { label: '完全关闭', description: '第三项不同' },
        ],
      },
    ],
  }
  assert.equal(askOn(multiDiffDesc, s), 0, 'visible descriptions must disambiguate otherwise same-label options')
})

await run('narrow333-answerOption2AndOffscreenOption3', async () => {
  const s0 = readAskScreen(narrow333Term)
  assert.equal(s0.kind, 'question')
  const log = { call: narrow333Call, index: 0 }

  // Answer option 2 (visible on screen): cursor 1 -> down -> cursor 2 -> enter -> done.
  const afterDownTo2 = narrow333Term.replace('❯ 1. 接口 + 缓存兜底 (Recommended)', '  1. 接口 + 缓存兜底 (Recommended)').replace('↓ 2. 只读缓存', '❯ 2. 只读缓存')
  const afterAnswered = '❯ ask me a long one\n● Got it, using cache only.'
  {
    const sent = []
    let cur = { text: narrow333Term, digest: 'd1' }
    const target = {
      key: 'test-opt2',
      agent: 'claude',
      screen: async () => cur,
      reply: async (b) => {
        sent.push(b.keys)
        if (b.keys?.join(',') === 'down') cur = { text: afterDownTo2, digest: 'd2' }
        else if (b.keys?.join(',') === 'enter') cur = { text: afterAnswered, digest: 'd3' }
      },
    }
    const end = await pickWithEnter(target, cur, s0, 2, log)
    assert.deepEqual(sent, [['down'], ['enter']], `option 2 keys: ${JSON.stringify(sent)}`)
    assert.equal(end.digest, 'd3')
  }

  // One answer keeps the instance it began on: when instance_id stays toolu_A,
  // every key carries toolu_A; if the screen switches to another prompt
  // (toolu_B) mid-flight, pickWithEnter stops immediately without sending Enter.
  {
    const sent = []
    let cur = { text: narrow333Term, digest: 'd1', instance_id: 'toolu_A' }
    const target = {
      key: 'test-pin-same',
      agent: 'claude',
      screen: async () => cur,
      reply: async (b) => {
        sent.push([b.keys.join(','), b.instance_id])
        if (b.keys?.join(',') === 'down') cur = { text: afterDownTo2, digest: 'd2', instance_id: 'toolu_A' }
        else if (b.keys?.join(',') === 'enter') cur = { text: afterAnswered, digest: 'd3' }
      },
    }
    await pickWithEnter(target, cur, s0, 2, log)
    assert.deepEqual(sent, [['down', 'toolu_A'], ['enter', 'toolu_A']], `every key of one answer for the instance it began on: ${JSON.stringify(sent)}`)
  }
  {
    const sent = []
    let cur = { text: narrow333Term, digest: 'd1', instance_id: 'toolu_A' }
    const target = {
      key: 'test-pin-swap',
      agent: 'claude',
      screen: async () => cur,
      reply: async (b) => {
        sent.push([b.keys.join(','), b.instance_id])
        if (b.keys?.join(',') === 'down') cur = { text: afterDownTo2, digest: 'd2', instance_id: 'toolu_B' }
        else if (b.keys?.join(',') === 'enter') cur = { text: afterAnswered, digest: 'd3' }
      },
    }
    await assert.rejects(() => pickWithEnter(target, cur, s0, 2, log), (err) => err?.constructor?.name === 'NotAsShown')
    assert.deepEqual(sent, [['down', 'toolu_A']], `must stop with zero further keys when instance_id changes mid-flight: ${JSON.stringify(sent)}`)
  }

  // Answer option 3 (NOT on initial screen!): cursor 1 -> down,down -> list scrolls so
  // option 1 leaves viewport and options 2, ❯ 3, 4. Type something. appear -> enter -> done.
  const scrolledTo3 = [
    '     固定脚本，请求额度接口，每分钟最多一次，请求失败时退回读缓存，并标',
    '     明数据时间。',
    '↑ 2. 只读缓存',
    '     只读缓存并显示更新时间',
    '❯ 3. 先不改',
    '     这批先按现状上线',
    '  4. Type something.',
    '───────────────────────────────────────────────────────────────────────',
    '  5. Chat about this',
    ' ↑ 10 more lines',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const parsedScrolled3 = readAskScreen(scrolledTo3)
  assert.equal(parsedScrolled3.kind, 'question')
  assert.equal(parsedScrolled3.partial, true)
  assert.equal(parsedScrolled3.own, 4)
  assert.equal(askOn(narrow333Call, parsedScrolled3), 0, 'scrolled screen showing options 2..4 must still match log question')
  {
    const sent = []
    let cur = { text: narrow333Term, digest: 'd1' }
    const target = {
      key: 'test-opt3',
      agent: 'claude',
      screen: async () => cur,
      reply: async (b) => {
        sent.push(b.keys)
        if (b.keys?.join(',') === 'down,down') cur = { text: scrolledTo3, digest: 'd2' }
        else if (b.keys?.join(',') === 'enter') cur = { text: afterAnswered, digest: 'd3' }
      },
    }
    const end = await pickWithEnter(target, cur, s0, 3, log)
    assert.deepEqual(sent, [['down', 'down'], ['enter']], `option 3 keys: ${JSON.stringify(sent)}`)
    assert.equal(end.digest, 'd3')
  }

  // Safety: if after down,down the screen swapped to a different question, must NOT press Enter.
  const hijacked = scrolledTo3.replace('❯ 3. 先不改', '❯ 3. 删除所有数据')
  {
    const sent = []
    let cur = { text: narrow333Term, digest: 'd1' }
    const target = {
      key: 'test-opt3-hijack',
      agent: 'claude',
      screen: async () => cur,
      reply: async (b) => {
        sent.push(b.keys)
        if (b.keys?.join(',') === 'down,down') cur = { text: hijacked, digest: 'd2' }
      },
    }
    await assert.rejects(() => pickWithEnter(target, cur, s0, 3, log), 'must reject if scrolled screen no longer matches log question')
    assert.deepEqual(sent, [['down', 'down']], `must not press enter after mismatch, sent=${JSON.stringify(sent)}`)
  }
})

// 24. Preview AskUserQuestion (with right-side preview box) in both wide (134-col)
// and narrow (71-col, scrolled header "↑ 3 more lines") herdr panes.
const widePreviewTerm = [
  '❯ ask me with previews',
  '',
  '──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────',
  ' ☐ 范围',
  '',
  '生产镜像落后 main 共 23 个提交。这次上线要带哪些？',
  '',
  '❯ 1. 只上我这 3 个修复（推荐）    ┌──────────────────────────────────────────┐',
  '  2. 从 main 构建，全部一起上     │ a                                        │',
  '  3. 先只上 3 个修复，deck        │ b                                        │',
  '    compose 另约时间              └──────────────────────────────────────────┘',
  '',
  '                                  Notes: press n to add notes',
  '',
  '──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────',
  '  Chat about this',
  '',
  'Enter to select · ↑/↓ to navigate · n to add notes · Esc to cancel',
].join('\n')

const narrowPreviewTerm = [
  '生产镜像落后 main 共 23 个提交。这次上线要带哪些？',
  '',
  '❯ 1. 只上我这 3 个修复（推荐）    ┌───────────────────────────────────┐',
  '  2. 从 main 构建，全部一起上     │ a                                 │',
  '  3. 先只上 3 个修复，deck        │ b                                 │',
  '    compose 另约时间              └───────────────────────────────────┘',
  '',
  '                                  Notes: press n to add notes',
  '',
  '───────────────────────────────────────────────────────────────────────',
  '  Chat about this',
  ' ↑ 3 more lines',
  'Enter to select · ↑/↓ to navigate · n to add notes · Esc to cancel',
].join('\n')

const previewCall = {
  id: 'toolu_preview01',
  name: 'AskUserQuestion',
  asks: [
    {
      header: '范围',
      question: '生产镜像落后 main 共 23 个提交。这次上线要带哪些？',
      multi: false,
      options: [
        { label: '只上我这 3 个修复（推荐）', preview: 'a\nb' },
        { label: '从 main 构建，全部一起上', preview: 'all' },
        { label: '先只上 3 个修复，deck compose 另约时间', preview: 'split' },
      ],
    },
  ],
}

await run('previewHerdr-wideAndNarrowPartial', () => {
  const sWide = readAskScreen(widePreviewTerm)
  assert.equal(sWide.kind, 'question', `expected wide preview question, got ${sWide.kind}`)
  assert.equal(sWide.beside, true)
  assert.equal(sWide.partial, undefined)
  assert.equal(askOn(previewCall, sWide), 0, 'wide preview screen must match log call')

  const sNarrow = readAskScreen(narrowPreviewTerm)
  assert.equal(sNarrow.kind, 'question', `expected narrow preview question, got ${sNarrow.kind}`)
  assert.equal(sNarrow.beside, true)
  assert.equal(sNarrow.partial, true)
  assert.equal(askOn(previewCall, sNarrow), 0, 'narrow 71-col partial preview screen must match log call')
  assert.equal(screenCall(sNarrow), undefined, 'partial narrow preview screen must not fabricate screenCall')

  // Wrapped right-column "Notes: press n to add\nnotes" must not corrupt option 3's wrapped label.
  const wrappedNotes = narrowPreviewTerm.replace(
    '                                  Notes: press n to add notes',
    '                                  Notes: press n to add\n                                  notes',
  )
  const sWrappedNotes = readAskScreen(wrappedNotes)
  assert.equal(sWrappedNotes.kind, 'question')
  assert.equal(askOn(previewCall, sWrappedNotes), 0, 'wrapped right-column Notes line must not break label match')

  // Mismatched preview options must not match.
  assert.equal(askOn(narrow333Call, sNarrow), -1, 'narrow preview screen must not match unrelated log call')
})

// 25. Reflow during answer (71↔134 cols): pre-send 409 screen_changed re-reads,
// strictly verifies same question, re-locates cursor, and succeeds; a genuine
// question change still refuses without sending any key to the new screen.
const wide318Term = [
  '❯ ask me a long one',
  '──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────',
  ' ☐ 额度来源',
  '',
  '│ Corral 要去掉对 cc-statusline 的依赖，自己获取 5 小时和周额度，用哪个来源？已查明：Claude Code',
  '│ 自己的日志里没有额度；它有额度缓存，但只在打开面板这类操作时更新（今天上午之后就没再变过，已超过 2',
  '│ 小时）。要拿到实时数据，只能调用内部用的额度接口，这需要用到主机上的登录令牌。',
  '',
  '❯ 1. 接口 + 缓存兜底 (Recommended)',
  '     主机上运行一段固定脚本，请求额度接口，每分钟最多一次，请求失败时退回读缓存，并标明数据时间。主机上运行一段固定脚本，请求额度接口',
  '     ，每分钟最多一次，请求失败时退回读缓存，并标明数据时间。主机上运行一段固定脚本，请求额度接口，每分钟最多一次，请求失败时退回读缓',
  '     存，并标明数据时间。',
  '  2. 只读缓存',
  '     只读缓存并显示更新时间',
  '  3. 先不改',
  '     这批先按现状上线',
  '  4. Type something.',
  '──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────',
  '  5. Chat about this',
  '',
  'Enter to select · ↑/↓ to navigate · Esc to cancel',
].join('\n')

await run('reflow-sameQuestionContinuesAfterScreenChanged', async () => {
  const sNarrow = readAskScreen(narrow333Term)
  assert.equal(sNarrow.kind, 'question')
  const sWide = readAskScreen(wide318Term)
  assert.equal(sWide.kind, 'question')
  const log = { call: narrow333Call, index: 0 }
  const afterAnswered = '❯ ask me a long one\n● answer one'

  // Case A: Card held 71-col screen (d-71), then pane restored to 134-col (d-134)
  // before the first key -> 409 screen_changed -> re-read wide screen -> down -> enter!
  const wideAt2 = wide318Term
    .replace('❯ 1. 接口 + 缓存兜底 (Recommended)', '  1. 接口 + 缓存兜底 (Recommended)')
    .replace('  2. 只读缓存', '❯ 2. 只读缓存')
  {
    const sent = []
    let cur = { text: wide318Term, digest: 'd-134' }
    const target = {
      key: 'reflow-71-to-134',
      agent: 'claude',
      screen: async () => cur,
      reply: async (b) => {
        sent.push({ digest: b.digest, keys: b.keys })
        if (b.digest !== cur.digest) throw new ApiError(409, 'screen_changed', 'the screen changed')
        if (b.keys?.join(',') === 'down') cur = { text: wideAt2, digest: 'd-134-2' }
        else if (b.keys?.join(',') === 'enter') cur = { text: afterAnswered, digest: 'd-done' }
      },
    }
    const end = await pickWithEnter(target, { text: narrow333Term, digest: 'd-71' }, sNarrow, 2, log)
    assert.deepEqual(sent, [
      { digest: 'd-71', keys: ['down'] },
      { digest: 'd-134', keys: ['down'] },
      { digest: 'd-134-2', keys: ['enter'] },
    ])
    assert.equal(end.digest, 'd-done')
  }

  // Case B: Card held 134-col screen (directDigit=true for option 3), pane shrank to
  // 71-col (partial, option 3 off-screen) -> 409 screen_changed -> re-read 71-col ->
  // switches to down,down -> scrolled option 3 verified -> enter!
  const scrolledTo3 = [
    '↑ 2. 只读缓存',
    '     只读缓存并显示更新时间',
    '❯ 3. 先不改',
    '     这批先按现状上线',
    '  4. Type something.',
    '───────────────────────────────────────────────────────────────────────',
    '  5. Chat about this',
    ' ↑ 10 more lines',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  {
    const sent = []
    let cur = { text: narrow333Term, digest: 'd-71' }
    const target = {
      key: 'reflow-134-to-71',
      agent: 'claude',
      screen: async () => cur,
      reply: async (b) => {
        sent.push({ digest: b.digest, keys: b.keys })
        if (b.digest !== cur.digest) throw new ApiError(409, 'screen_changed', 'the screen changed')
        if (b.keys?.join(',') === 'down,down') cur = { text: scrolledTo3, digest: 'd-71-3' }
        else if (b.keys?.join(',') === 'enter') cur = { text: afterAnswered, digest: 'd-done' }
      },
    }
    const end = await pickWithEnter(target, { text: wide318Term, digest: 'd-134' }, sWide, 3, log, true)
    assert.deepEqual(sent, [
      { digest: 'd-134', keys: ['3'] },
      { digest: 'd-71', keys: ['down', 'down'] },
      { digest: 'd-71-3', keys: ['enter'] },
    ])
    assert.equal(end.digest, 'd-done')
  }

  // Case C: Narrow preview -> down succeeds at 71-col -> reflows to 134-col BEFORE enter ->
  // enter hits 409 screen_changed -> re-reads 134-col preview (cursor still on 2) -> retries enter!
  const sNarrowPrev = readAskScreen(narrowPreviewTerm)
  assert.equal(sNarrowPrev.kind, 'question')
  const narrowPrevAt2 = narrowPreviewTerm
    .replace('❯ 1. 只上我这 3 个修复（推荐）', '  1. 只上我这 3 个修复（推荐）')
    .replace('  2. 从 main 构建，全部一起上', '❯ 2. 从 main 构建，全部一起上')
  const widePrevAt2 = widePreviewTerm
    .replace('❯ 1. 只上我这 3 个修复（推荐）', '  1. 只上我这 3 个修复（推荐）')
    .replace('  2. 从 main 构建，全部一起上', '❯ 2. 从 main 构建，全部一起上')
  {
    const sent = []
    let cur = { text: narrowPreviewTerm, digest: 'p-71-1' }
    let enterOnce = false
    const target = {
      key: 'reflow-preview-midstep',
      agent: 'claude',
      screen: async () => cur,
      reply: async (b) => {
        sent.push({ digest: b.digest, keys: b.keys })
        if (b.keys?.join(',') === 'down') {
          cur = { text: narrowPrevAt2, digest: 'p-71-2' }
          return
        }
        if (b.keys?.join(',') === 'enter' && !enterOnce) {
          enterOnce = true
          // Pane reflowed to 134 cols right before Enter arrived on host.
          cur = { text: widePrevAt2, digest: 'p-134-2' }
          throw new ApiError(409, 'screen_changed', 'the screen changed')
        }
        if (b.digest !== cur.digest) throw new ApiError(409, 'screen_changed', 'the screen changed')
        if (b.keys?.join(',') === 'enter') cur = { text: '❯ ask me with previews\n● done', digest: 'p-done' }
      },
    }
    const end = await pickWithEnter(target, cur, sNarrowPrev, 2, { call: previewCall, index: 0 })
    assert.deepEqual(sent, [
      { digest: 'p-71-1', keys: ['down'] },
      { digest: 'p-71-2', keys: ['enter'] },
      { digest: 'p-134-2', keys: ['enter'] },
    ])
    assert.equal(end.digest, 'p-done')
  }
})

await run('reflow-differentQuestionRejectedAfterScreenChanged', async () => {
  const sNarrow = readAskScreen(narrow333Term)
  assert.equal(sNarrow.kind, 'question')
  const log = { call: narrow333Call, index: 0 }

  // Screen changed to a DIFFERENT question (preview question) -> MUST refuse, no second reply!
  {
    const sent = []
    const cur = { text: narrowPreviewTerm, digest: 'd-other-q' }
    const target = {
      key: 'reflow-changed-to-other-q',
      agent: 'claude',
      screen: async () => cur,
      reply: async (b) => {
        sent.push({ digest: b.digest, keys: b.keys })
        throw new ApiError(409, 'screen_changed', 'the screen changed')
      },
    }
    await assert.rejects(
      () => pickWithEnter(target, { text: narrow333Term, digest: 'd-71' }, sNarrow, 2, log),
      (e) => e instanceof ApiError && e.code === 'screen_changed',
      'must reject with screen_changed when screen replaced by a different question',
    )
    assert.deepEqual(sent, [{ digest: 'd-71', keys: ['down'] }], 'must not retry keys on a different question')
  }

  // Screen changed to a Bash permission prompt -> MUST refuse, no second reply!
  {
    const sent = []
    const bashPerm = '────────────────\n Bash command\n   rm -rf /tmp/x\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n Esc to cancel'
    const cur = { text: bashPerm, digest: 'd-perm' }
    const target = {
      key: 'reflow-changed-to-perm',
      agent: 'claude',
      screen: async () => cur,
      reply: async (b) => {
        sent.push({ digest: b.digest, keys: b.keys })
        throw new ApiError(409, 'screen_changed', 'the screen changed')
      },
    }
    await assert.rejects(
      () => pickWithEnter(target, { text: narrow333Term, digest: 'd-71' }, sNarrow, 2, log),
      (e) => e instanceof ApiError && e.code === 'screen_changed',
      'must reject with screen_changed when screen replaced by permission prompt',
    )
    assert.deepEqual(sent, [{ digest: 'd-71', keys: ['down'] }], 'must not retry keys on permission prompt')
  }
})

// 26. Real Claude Code 2.1.312 truncated side-by-side preview screens:
// exact screen (opt 2 selected, 1 lines hidden) + opt 1 selected + N>1 lines hidden + untruncated.
await run('truncatedPreviewBesideScreen', () => {
  const parityDir = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', 'internal', 'convo', 'testdata', 'menu-parity')
  const cases = [
    { file: 'claude-preview-truncated-opt2.txt', selected: 2 },
    { file: 'claude-preview-truncated-opt1.txt', selected: 1 },
    { file: 'claude-preview-truncated-multi-lines.txt', selected: 2 },
    { file: 'claude-preview-untruncated.txt', selected: 2 },
  ]
  const dbCall = {
    id: 'toolu_db_preview',
    name: 'AskUserQuestion',
    asks: [
      {
        header: 'Database',
        question: 'Which database should the service use?',
        multi: false,
        options: [
          { label: 'PostgreSQL', preview: 'db.Open("postgres", os.Getenv("DB_URL"))\n// managed' },
          { label: 'SQLite', preview: 'db.Open("sqlite", "app.db")\n// no server to run' },
          { label: 'Redis', preview: 'redis.NewClient(...)' },
        ],
      },
      {
        header: 'Features',
        question: 'Which features?',
        multi: true,
        options: [{ label: 'Auth' }, { label: 'Metrics' }],
      },
    ],
  }
  for (const tc of cases) {
    const raw = readFileSync(resolve(parityDir, tc.file), 'utf8')
    const s = readAskScreen(raw)
    assert.equal(s.kind, 'question', `${tc.file}: expected question, got ${s.kind}`)
    assert.equal(s.beside, true, `${tc.file}: expected beside=true`)
    assert.deepEqual(
      s.options.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor })),
      [
        { n: 1, label: 'PostgreSQL', cursor: tc.selected === 1 },
        { n: 2, label: 'SQLite', cursor: tc.selected === 2 },
        { n: 3, label: 'Redis', cursor: tc.selected === 3 },
      ],
      `${tc.file}: options mismatch`,
    )
    assert.equal(askOn(dbCall, s), 0, `${tc.file}: askOn must match question 0`)
  }
})

// 27. Approval card refusal error mapping: 409 menu_unreadable and other non-screen-changed
// refusals must show their own specific prompt, NEVER "reply.changed" ("屏幕已经变了").
await run('askCardErrorMappingMenuUnreadable', async () => {
  const expectedMap = [
    ['screen_changed', 'reply.changed'],
    ['menu_unreadable', 'error.menu_unreadable'],
    ['menu_changed', 'reply.menuChanged'],
    ['already_answered', 'reply.answered'],
    ['not_waiting', 'reply.notWaiting'],
    ['cannot_verify', 'error.cannot_verify'],
    ['busy', 'herdr.busy'],
    ['herdr_busy', 'herdr.busy'],
    ['pane_moved', 'error.pane_moved'],
    ['agent_changed', 'error.agent_changed'],
    ['host_error', 'error.host_error'],
    ['send_failed', 'error.send_failed'],
    ['ssh_channels_busy', 'error.ssh_channels_busy'],
    ['text_invalid', 'error.text_invalid'],
    ['text_too_long', 'error.text_too_long'],
  ]
  for (const [code, wantKey] of expectedMap) {
    const got = askRefusalText(new ApiError(409, code, 'raw msg'))
    assert.equal(got, wantKey, `askRefusalText(${code}) = ${got}, want ${wantKey}`)
    if (code !== 'screen_changed') {
      assert.notEqual(got, 'reply.changed', `${code} must NOT map to reply.changed`)
    }
  }

  // pickWithEnter must propagate 409 menu_unreadable directly (not swallow into Unsure or retry as screen_changed).
  const parityDir = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', 'internal', 'convo', 'testdata', 'menu-parity')
  const screenOpt2 = readFileSync(resolve(parityDir, 'claude-preview-truncated-opt2.txt'), 'utf8')
  const q0 = readAskScreen(screenOpt2)
  assert.equal(q0.kind, 'question')
  let calls = 0
  const target = {
    key: 'menu-unreadable-propagation',
    agent: 'claude',
    screen: async () => ({ text: screenOpt2, digest: 'd2' }),
    reply: async () => {
      calls++
      throw new ApiError(409, 'menu_unreadable', 'could not read the options clearly')
    },
  }
  await assert.rejects(
    () => pickWithEnter(target, { text: screenOpt2, digest: 'd2' }, q0, 2),
    (e) => e instanceof ApiError && e.status === 409 && e.code === 'menu_unreadable',
    'pickWithEnter must propagate 409 menu_unreadable directly',
  )
  assert.equal(calls, 1, 'pickWithEnter must not retry 409 menu_unreadable as a screen_changed reflow')
})

// 28. Multi-select AskUserQuestion with Submit row (with and without side-by-side preview):
// cursor on option 1, option 4, or Submit must parse cleanly without merging Submit into option 4.
await run('multiSelectSubmitWithAndWithoutPreview', () => {
  const parityDir = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', 'internal', 'convo', 'testdata', 'menu-parity')
  const featuresCall = {
    id: 'toolu_features_multi',
    name: 'AskUserQuestion',
    asks: [
      {
        header: 'Database',
        question: 'Which database should the service use?',
        multi: false,
        options: [{ label: 'PostgreSQL' }, { label: 'SQLite' }, { label: 'Redis' }],
      },
      {
        header: 'Features',
        question: 'Which features should be on at launch?',
        multi: true,
        options: [
          { label: 'Search', description: 'Full-text search' },
          { label: 'Export', description: 'CSV and JSON export' },
          { label: 'Webhooks', description: 'Call out on changes' },
        ],
      },
    ],
  }

  for (const tc of [
    { file: 'claude-multiselect-opt1.txt', cursorOpt: 1, submitCursor: false },
    { file: 'claude-multiselect-submit.txt', cursorOpt: null, submitCursor: true },
    { file: 'claude-multiselect-opt4.txt', cursorOpt: 4, submitCursor: false },
  ]) {
    const raw = readFileSync(resolve(parityDir, tc.file), 'utf8')
    const s = readAskScreen(raw)
    assert.equal(s.kind, 'question', `${tc.file}: expected question, got ${s.kind}`)
    assert.equal(s.multi, true, `${tc.file}: expected multi=true`)
    assert.equal(s.beside, false, `${tc.file}: expected beside=false`)
    assert.equal(s.own, 4, `${tc.file}: expected own=4`)
    assert.deepEqual(s.submit, { cursor: tc.submitCursor }, `${tc.file}: submit cursor mismatch`)
    assert.deepEqual(
      s.options.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor, ticked: o.ticked, desc: o.desc })),
      [
        { n: 1, label: 'Search', cursor: tc.cursorOpt === 1, ticked: true, desc: 'Full-text search' },
        { n: 2, label: 'Export', cursor: tc.cursorOpt === 2, ticked: false, desc: 'CSV and JSON export' },
        { n: 3, label: 'Webhooks', cursor: tc.cursorOpt === 3, ticked: true, desc: 'Call out on changes' },
        { n: 4, label: 'Type something', cursor: tc.cursorOpt === 4, ticked: false, desc: undefined },
      ],
      `${tc.file}: options mismatch`,
    )
    assert.equal(askOn(featuresCall, s), 1, `${tc.file}: askOn must match Features question (index 1)`)
  }

  // Multi-select WITH side-by-side truncated preview box extending alongside "❯    Submit":
  // Submit must not be merged into option 4's under text, and submit.cursor must be true.
  const besideSubmit = [
    '←  ☒ Database  ☒ Features  ✔ Submit  →',
    '',
    'Which features should be on at launch?',
    '',
    '  1. [✔] Search                   ┌──────────────────────────────────────────┐',
    '  2. [ ] Export                   │ // full-text search                      │',
    '  3. [✔] Webhooks                 ├─── ✂ ─── 2 lines hidden ─────────────────┤',
    '  4. [ ] Type something           │ // custom input                          │',
    '❯    Submit                       └──────────────────────────────────────────┘',
    '',
    '                                  Notes: press n to add notes',
    '',
    '──────────────────────────────────────────────────────────────────────────────────────────────────',
    '  Chat about this',
    '',
    'Enter to select · ↑/↓ to navigate · n to add notes · Tab to switch questions · Esc to cancel',
  ].join('\n')
  const sb = readAskScreen(besideSubmit)
  assert.equal(sb.kind, 'question', `besideSubmit: expected question, got ${sb.kind}`)
  assert.equal(sb.multi, true)
  assert.equal(sb.beside, true)
  assert.equal(sb.own, 4)
  assert.deepEqual(sb.submit, { cursor: true })
  assert.equal(sb.options[3].under, undefined, 'besideSubmit: Submit must not merge into option 4 under text')
  assert.equal(askOn(featuresCall, sb), 1, 'besideSubmit: askOn must match Features question (index 1)')
})

// Review your answers with Claude Code's titled bottom border (review1208.txt):
// single-dash right edge, CJK session name, English session name, and thick ━ border.
const review1208Lines = [
  '────────────────────────────────────────────────────────────────────────────────',
  '←  ☒ 讨论功能  ☒ 段落讨论  ✔ Submit  →',
  '',
  'Review your answers',
  '',
  '  │ ● 讨论的「类型标签」（疑问、纠错、复现结果、合作意向）和作者的「标记已处理',
  '  │   并写处理说明」，要不要删？',
  '    → 标记已处理并写处理说明',
  '    的作用是什么，为什么我们要给作者开放这种功能，有需要吗。',
  '  ● 段落讨论（选中正文某一段后在侧边讨论）要不要保留？',
  '    → 保留 (Recommended)',
  '',
  '❯ 1. Submit answers',
  '  2. Cancel',
  '──────────────────────────────────────────────────────── Acme 团队内部博客系统 ─',
]
const review1208 = review1208Lines.join('\n')
const review1208English = [
  ...review1208Lines.slice(0, -1),
  '─────────────────────────────────────────────────────── my-feature-session ─',
].join('\n')
const review1208Thick = [
  ...review1208Lines.slice(0, -1),
  '━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━ Acme 团队内部博客系统 ━',
].join('\n')

await run('review1208TitledBottomBorder', () => {
  for (const [label, sample] of [
    ['review1208', review1208],
    ['review1208English', review1208English],
    ['review1208Thick', review1208Thick],
  ]) {
    const r = readAskScreen(sample)
    assert.equal(r.kind, 'review', `${label}: expected review, got ${r.kind}`)
    assert.equal(r.incomplete, false, `${label}: expected incomplete=false`)
    assert.deepEqual(
      r.answers,
      [
        {
          question: '讨论的「类型标签」（疑问、纠错、复现结果、合作意向）和作者的「标记已处理并写处理说明」，要不要删？',
          answer: '标记已处理并写处理说明的作用是什么，为什么我们要给作者开放这种功能，有需要吗。',
        },
        {
          question: '段落讨论（选中正文某一段后在侧边讨论）要不要保留？',
          answer: '保留 (Recommended)',
        },
      ],
      `${label}: answers mismatch`,
    )
    assert.deepEqual(
      r.options.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor })),
      [
        { n: 1, label: 'Submit answers', cursor: true },
        { n: 2, label: 'Cancel', cursor: false },
      ],
      `${label}: options mismatch`,
    )
    assert.equal(reviewAsDrawn(r), true, `${label}: reviewAsDrawn must be true`)

    // menu.ts choices() must also recognize the numbered menu above a titled bottom border.
    const opts = choices(sample, 'claude')
    assert.deepEqual(
      opts.map((o) => o.label),
      ['Submit answers', 'Cancel'],
      `${label}: menu.choices mismatch`,
    )
  }

  // Guard 1: titled border BETWEEN "Review your answers" and the menu means another
  // dialog started below a stale review — must still be rejected as unknown.
  const staleReviewWithTitledBorder = [
    'Review your answers',
    '  ● Earlier question?',
    '    → Yes',
    '──────────────────────────────────────────────────────── Acme 团队内部博客系统 ─',
    '❯ 1. Submit answers',
    '  2. Cancel',
  ].join('\n')
  assert.equal(
    readAskScreen(staleReviewWithTitledBorder).kind,
    'unknown',
    'titled border between Review your answers and menu must be rejected',
  )

  // Guard 2: arbitrary non-border text line after the menu must still be rejected.
  const reviewWithArbitraryTail = [
    ...review1208Lines.slice(0, -1),
    'Acme 团队内部博客系统',
  ].join('\n')
  assert.equal(
    readAskScreen(reviewWithArbitraryTail).kind,
    'unknown',
    'plain text line after menu must not be accepted as border',
  )
  assert.deepEqual(choices(reviewWithArbitraryTail, 'claude'), [], 'menu.choices must reject arbitrary tail text')

  // noticeDialog.ts must strip a trailing titled bottom border (without merging it
  // into the last action's hint) and still reject arbitrary trailing text.
  const noticeWithTitledBorder = [
    '────────────────────────────────────────────────────────────────────────────────',
    'Important configuration change notice',
    '',
    'Enter to continue · Esc to cancel',
    '──────────────────────────────────────────────────────── Acme 团队内部博客系统 ─',
  ]
  const n1 = readNoticeDialog(noticeWithTitledBorder)
  assert.ok(n1, 'noticeDialog should parse when followed by a titled bottom border')
  assert.deepEqual(n1.actions, [
    { key: 'enter', hint: 'continue' },
    { key: 'esc', hint: 'cancel' },
  ])
  assert.equal(
    readNoticeDialog([...noticeWithTitledBorder.slice(0, -1), '', 'Unexpected trailing text']),
    null,
    'noticeDialog must still reject arbitrary trailing text',
  )
})

// Round-2 adversarial review regressions (Items 1-5):
await run('round2-quotedMenuAndHeredocApproval', () => {
  // 1a. Quoted menu with cursor + titled rule inside question body must be rejected (never grab first menu).
  const quotedWithRule = [
    '────────────────',
    '☐ Environment',
    '',
    'The earlier dialog looked like this:',
    '❯ 1. Leave unchanged',
    '  2. Dry run',
    '  3. Type something.',
    '──── End of example ────',
    'Which action should we take?',
    '',
    '❯ 1. Dry run',
    '  2. Apply changes',
    '  3. Type something.',
    'Enter to select · Tab/Arrow keys to navigate · Esc to cancel',
  ].join('\n')
  assert.equal(readAskScreen(quotedWithRule).kind, 'unknown')
  assert.deepEqual(choices(quotedWithRule, 'claude'), [])

  // 1b. Quoted menu with cursor WITHOUT divider rule must also be rejected.
  const quotedNoRule = quotedWithRule.replace('──── End of example ────\n', '')
  assert.equal(readAskScreen(quotedNoRule).kind, 'unknown')
  assert.deepEqual(choices(quotedNoRule, 'claude'), [])

  // 1c. Plain numbered prose list (NO cursor) in question body must still parse the real bottom menu.
  const plainListInQuestion = [
    '────────────────',
    '☐ Environment',
    '',
    'Consider both rules:',
    '  1. Keep backups',
    '  2. Verify staging',
    'Which action should we take?',
    '',
    '❯ 1. Dry run',
    '  2. Apply changes',
    '  3. Type something.',
    'Enter to select · Tab/Arrow keys to navigate · Esc to cancel',
  ].join('\n')
  const rPlain = readAskScreen(plainListInQuestion)
  assert.equal(rPlain.kind, 'question')
  assert.deepEqual(
    rPlain.options.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor })),
    [
      { n: 1, label: 'Dry run', cursor: true },
      { n: 2, label: 'Apply changes', cursor: false },
      { n: 3, label: 'Type something.', cursor: false },
    ],
  )

  // 2. Bash approval heredoc containing indented titled rule & "Bash command" (and even column-0 pure rule) must preserve full command.
  const heredocApproval = [
    '────────────────',
    'Bash command',
    '',
    "  cat <<'EOF' > notes.txt",
    '  ──── Output summary ────',
    '  Bash command',
    '  echo hello',
    '  EOF',
    '',
    'Do you want to proceed?',
    '',
    '❯ 1. Yes',
    '  2. No',
    'Esc to cancel',
  ].join('\n')
  const blk = promptBlock(heredocApproval)
  assert.ok(blk && blk.head === 'Bash command')
  assert.ok(blk.lines.some((l) => l.includes("cat <<'EOF' > notes.txt")), `missing heredoc start: ${JSON.stringify(blk.lines)}`)
  assert.ok(blk.lines.some((l) => l.includes('──── Output summary ────')), `missing inner rule: ${JSON.stringify(blk.lines)}`)
  assert.ok(blk.lines.some((l) => l.includes('echo hello')))

  const heredocCol0Rule = heredocApproval.replace('  ──── Output summary ────', '────────────────')
  const blkCol0 = promptBlock(heredocCol0Rule)
  assert.ok(blkCol0 && blkCol0.head === 'Bash command')
  assert.ok(blkCol0.lines.some((l) => l.includes("cat <<'EOF' > notes.txt")), `col-0 inner rule truncated command: ${JSON.stringify(blkCol0.lines)}`)
})

// Claude Code 2.1.340 / 2.1.341 new AskUserQuestion UI fixtures & interactions:
await run('claude-2.1.341-real-fixtures-and-interactions', async () => {
  const fixtureDir = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', 'testdata', 'screens')
  const load = (name) => readFileSync(resolve(fixtureDir, name), 'utf8')

  const ask1Dialog = load('real-2.1.341-ask1-dialog.txt')
  const ask1TypeElse = load('real-2.1.341-ask1-type-else.txt')
  const askMultiQ1 = load('real-2.1.341-askmulti-q1.txt')
  const askMultiQ2Multi = load('real-2.1.341-askmulti-q2-multi.txt')
  const askMultiQ2Own = load('real-2.1.341-askmulti-q2-own.txt')
  const askMultiQ2Next = load('real-2.1.341-askmulti-q2-next.txt')
  const longQ1 = load('real-2.1.341-longask-q1.txt')
  const longQ2 = load('real-2.1.341-longask-q2.txt')
  const longRevPartial = load('real-2.1.341-longask-review-partial.txt')
  const longRevAll = load('real-2.1.341-longaskd-review-all.txt')
  const long340RevAll = load('real-2.1.340-longask-review-all.txt')
  const cancelled = load('real-2.1.341-longaskd-cancelled.txt')

  // 1. Single question ("Ask · Port") + askOn + screenCall
  const s1 = readAskScreen(ask1Dialog)
  assert.equal(s1.kind, 'question')
  assert.equal(s1.question, 'Which port?')
  assert.deepEqual(s1.tabs, [])
  assert.equal(s1.own, 3)
  assert.equal(s1.multi, false)
  assert.ok(screenCall(s1), 'screenCall should accept Type something else')
  const ask1Call = {
    id: 'toolu_ask1',
    name: 'AskUserQuestion',
    asks: [
      {
        header: 'Port',
        question: 'Which port?',
        multi: false,
        options: [
          { label: '8080', description: 'The usual' },
          { label: '3000', description: "Node's" },
        ],
      },
    ],
  }
  assert.equal(askOn(ask1Call, s1), 0)

  // pickWithEnter when cursor is on Type something else must NOT send direct digit '2'
  // (would type '2' into the input box); it must navigate with up + enter instead.
  const s1Own = readAskScreen(ask1TypeElse)
  assert.equal(s1Own.kind, 'question')
  assert.equal(s1Own.options.find((o) => o.cursor)?.n, 3)
  const sent1 = []
  let cur1 = ask1TypeElse
  const target1 = {
    key: 'k',
    agent: 'claude',
    screen: async () => ({ text: cur1, digest: 'd-' + sent1.length, instance_id: 'toolu_ask1' }),
    reply: async (b) => {
      sent1.push(b.keys)
      if (b.keys.includes('up')) {
        cur1 = ask1Dialog.replace('❯ 1. 8080', '  1. 8080').replace('  2. 3000', '❯ 2. 3000')
      } else if (b.keys.includes('enter')) {
        cur1 = cancelled
      }
    },
  }
  await pickWithEnter(target1, { text: ask1TypeElse, digest: 'd0', instance_id: 'toolu_ask1' }, s1Own, 2, { call: ask1Call, index: 0 }, true)
  assert.deepEqual(sent1, [['up'], ['enter']], 'pickWithEnter on Type something else must move off input row before confirming')

  // 2. Multi-question Q1 & Q2 (multi-select with Next row)
  const multiCall = {
    id: 'toolu_multi',
    name: 'AskUserQuestion',
    asks: [
      {
        header: 'Database',
        question: 'Which database should the service use?',
        multi: false,
        options: [
          { label: 'PostgreSQL', description: 'Relational, strong consistency' },
          { label: 'SQLite', description: 'One file, no server' },
          { label: 'Redis', description: 'In memory' },
        ],
      },
      {
        header: 'Features',
        question: 'Which features should be on at launch?',
        multi: true,
        options: [
          { label: 'Search', description: 'Full-text search' },
          { label: 'Export', description: 'CSV and JSON export' },
          { label: 'Webhooks', description: 'Call out on changes' },
        ],
      },
    ],
  }
  const sm1 = readAskScreen(askMultiQ1)
  assert.equal(askOn(multiCall, sm1), 0)
  const sm2 = readAskScreen(askMultiQ2Multi)
  assert.equal(sm2.kind, 'question')
  assert.equal(sm2.multi, true)
  assert.equal(sm2.own, 4)
  assert.deepEqual(sm2.submit, { cursor: false, label: 'Next' })
  assert.equal(askOn(multiCall, sm2), 1)
  assert.deepEqual(
    sm2.options.map((o) => ({ n: o.n, ticked: o.ticked })),
    [
      { n: 1, ticked: true },
      { n: 2, ticked: false },
      { n: 3, ticked: true },
      { n: 4, ticked: false },
    ],
  )

  // toggleTick from cursor on "4. [ ] Type something else" must move off input row first, then toggle option 2.
  const sm2Own = readAskScreen(askMultiQ2Own)
  assert.equal(sm2Own.kind, 'question')
  assert.equal(sm2Own.options.find((o) => o.cursor)?.n, 4)
  const sentToggle = []
  let curToggle = askMultiQ2Own
  const targetToggle = {
    key: 'k',
    agent: 'claude',
    screen: async () => ({ text: curToggle, digest: 'dt-' + sentToggle.length, instance_id: 'toolu_multi' }),
    reply: async (b) => {
      sentToggle.push(b.keys)
      if (b.keys.includes('up')) {
        curToggle = askMultiQ2Multi.replace('❯ 1. [✔] Search', '  1. [✔] Search').replace('  2. [ ] Export', '❯ 2. [ ] Export')
      } else if (b.keys.includes('2')) {
        curToggle = curToggle.replace('❯ 2. [ ] Export', '❯ 2. [✔] Export')
      }
    },
  }
  await toggleTick(targetToggle, { text: askMultiQ2Own, digest: 'dt0', instance_id: 'toolu_multi' }, sm2Own, 2, { call: multiCall, index: 1 })
  assert.deepEqual(sentToggle, [['up', 'up'], ['2']], 'toggleTick must move off Type something else before sending digit')

  // submitMulti navigates down to "Next" and presses Enter to reach compact review.
  const sentSub = []
  let curSub = askMultiQ2Multi
  const targetSub = {
    key: 'k',
    agent: 'claude',
    screen: async () => ({ text: curSub, digest: 'ds-' + sentSub.length, instance_id: 'toolu_multi' }),
    reply: async (b) => {
      sentSub.push(b.keys)
      if (b.keys.every((k) => k === 'down')) {
        curSub = askMultiQ2Next
      } else if (b.keys.includes('enter')) {
        curSub = longRevAll
      }
    },
  }
  const afterNext = await submitMulti(targetSub, { text: askMultiQ2Multi, digest: 'ds0', instance_id: 'toolu_multi' }, sm2, { call: multiCall, index: 1 })
  assert.deepEqual(sentSub, [['down', 'down', 'down', 'down'], ['enter']])
  assert.equal(readAskScreen(afterNext.text).kind, 'review')

  // 3. Long wrapped Chinese questions + compact review (partial & all, 2.1.340 & 2.1.341)
  const sq1 = readAskScreen(longQ1)
  const sq2 = readAskScreen(longQ2)
  assert.equal(sq1.kind, 'question')
  assert.equal(sq2.kind, 'question')
  assert.deepEqual(sq2.tabs, [
    { label: '平台数据', answered: true },
    { label: '收藏', answered: false },
  ])

  const rPart = readAskScreen(longRevPartial)
  assert.equal(rPart.kind, 'review')
  assert.equal(rPart.compact, true)
  assert.equal(rPart.incomplete, true)
  assert.equal(reviewAsDrawn(rPart), true)
  assert.deepEqual(rPart.answers, [
    { question: '平台数据', answer: 'Not answered' },
    { question: '收藏', answer: '不加，有「有用」就够' },
  ])

  for (const raw of [longRevAll, long340RevAll]) {
    const rAll = readAskScreen(raw)
    assert.equal(rAll.kind, 'review')
    assert.equal(rAll.compact, true)
    assert.equal(rAll.incomplete, false)
    assert.equal(reviewAsDrawn(rAll), true)
    assert.deepEqual(rAll.answers, [
      { question: '平台数据', answer: '用到第 4 级' },
      { question: '收藏', answer: '不加，有「有用」就够' },
    ])
  }

  // pickReview selects Cancel (option 2) via down + enter on compact review.
  const sentRev = []
  let curRev = longRevPartial
  const targetRev = {
    key: 'k',
    agent: 'claude',
    screen: async () => ({ text: curRev, digest: 'dr-' + sentRev.length, instance_id: 'toolu_long' }),
    reply: async (b) => {
      sentRev.push(b.keys)
      if (b.keys.includes('down')) {
        curRev = longRevPartial.replace('❯ 1. Submit answers', '  1. Submit answers').replace('  2. Cancel', '❯ 2. Cancel')
      } else if (b.keys.includes('enter')) {
        curRev = cancelled
      }
    },
  }
  await pickReview(targetRev, { text: longRevPartial, digest: 'dr0', instance_id: 'toolu_long' }, 2, rPart)
  assert.deepEqual(sentRev, [['down'], ['enter']])

  // Cancelled screen is rejected as unknown.
  assert.equal(readAskScreen(cancelled).kind, 'unknown')
  assert.deepEqual(choices(cancelled, 'claude'), [])

  // i18n keys for compact review header & unanswered text exist in both zh and en.
  const i18nSrc = readFileSync(resolve(dirname(fileURLToPath(import.meta.url)), '..', 'src', 'i18n.ts'), 'utf8')
  assert.match(i18nSrc, /'ask\.reviewHeader':\s*'\{header\}：'/, 'zh ask.reviewHeader missing')
  assert.match(i18nSrc, /'ask\.reviewHeader':\s*'\{header\}:'/, 'en ask.reviewHeader missing')
  assert.match(i18nSrc, /'ask\.reviewNotAnswered':\s*'未回答'/, 'zh ask.reviewNotAnswered missing')
  assert.match(i18nSrc, /'ask\.reviewNotAnswered':\s*'Not answered'/, 'en ask.reviewNotAnswered missing')
})

// Narrow 2.1.345+ single-question multi-select ("space to toggle · esc to cancel"),
// narrow single-select ("enter to select · esc to cancel" / "←/→ to switch · ..."),
// wrapped 2-line tab bars (2.1.340+ and legacy), and compact review with wrapped tab bar.
await run('narrowAskFootersAndWrappedTabBars', () => {
  // (1) Single-question multi-select with │-wrapped question and "space to toggle · esc to cancel".
  const singleMulti = [
    '────────────────────────────────────────',
    '  Ask · 混排',
    '',
    '  │ 要不要把 notify 的 Bark',
    '  │ 地址写进 .env？',
    '  ❯ 1. [ ] 写进 .env（推荐）',
    '           与现有密钥放在一起',
    '    2. [ ] Keep it out',
    '           Only a comment',
    '    3. [ ] Type something else',
    '       Submit',
    '',
    '  space to toggle · esc to cancel',
  ].join('\n')
  const rSingleMulti = readAskScreen(singleMulti)
  assert.equal(rSingleMulti.kind, 'question', `single-question multi-select must parse, got ${rSingleMulti.kind}`)
  assert.equal(rSingleMulti.multi, true)
  assert.equal(rSingleMulti.question, '要不要把 notify 的 Bark地址写进 .env？')
  assert.deepEqual(
    rSingleMulti.options.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor, ticked: o.ticked })),
    [
      { n: 1, label: '写进 .env（推荐）', cursor: true, ticked: false },
      { n: 2, label: 'Keep it out', cursor: false, ticked: false },
      { n: 3, label: 'Type something else', cursor: false, ticked: false },
    ],
  )
  assert.deepEqual(rSingleMulti.submit, { cursor: false })
  assert.equal(rSingleMulti.own, 3)

  // (2) Wrapped 2.1.340+ tab bar with Submit-only continuation line (with and without blank line).
  const wrapSubmitOnly = [
    '────────────────────────────────────────────',
    '  Ask  目标环境   发布窗口   回滚方式',
    '   Submit',
    '',
    '  本次演练先在哪个环境执行？',
    '  ❯ 1. 开发集群',
    '       先在开发环境验证流程',
    '    2. 预发集群',
    '       在预发环境做全量演练',
    '    3. Type something else',
    '',
    '  enter to select · esc to cancel',
  ].join('\n')
  for (const raw of [wrapSubmitOnly, wrapSubmitOnly.replace('   Submit\n\n', '   Submit\n')]) {
    const r = readAskScreen(raw)
    assert.equal(r.kind, 'question')
    assert.deepEqual(
      r.tabs.map((tb) => tb.label),
      ['目标环境', '发布窗口', '回滚方式'],
    )
    assert.equal(r.question, '本次演练先在哪个环境执行？')
    assert.equal(r.options.length, 3)
  }

  // (3) Wrapped 2.1.340+ tab bar with remaining header + Submit, │-wrapped question, and "←/→ to switch" footer.
  const wrapHeaderAndSubmit = [
    '─────────────────────────────────────────────────',
    '  Ask  部署区域 ✔   日志级别   通知渠道',
    '   QA 验收   Submit',
    '',
    '  │ 切换期间服务端采用什么日志级别？',
    '  │ 这会影响磁盘占用和排障速度。',
    '  ❯ 1. [ ] 保持 info',
    '           只记录关键状态变更',
    '    2. [ ] 临时 debug',
    '           输出完整请求链路',
    '    3. [ ] Type something else',
    '       Next',
    '',
    '  ←/→ to switch · space to toggle · esc to cancel',
  ].join('\n')
  const rWrap4 = readAskScreen(wrapHeaderAndSubmit)
  assert.equal(rWrap4.kind, 'question')
  assert.equal(rWrap4.multi, true)
  assert.deepEqual(rWrap4.tabs, [
    { label: '部署区域', answered: true },
    { label: '日志级别', answered: false },
    { label: '通知渠道', answered: false },
    { label: 'QA 验收', answered: false },
  ])
  assert.equal(rWrap4.question, '切换期间服务端采用什么日志级别？这会影响磁盘占用和排障速度。')
  assert.deepEqual(rWrap4.submit, { cursor: false, label: 'Next' })

  // (4) Wrapped legacy icon tab bar.
  const wrapLegacy = [
    '────────────────────────────────────────',
    '←  ☒ 目标环境  ☐ 发布窗口',
    '   ☐ 回滚方式  ✔ Submit  →',
    '',
    '本次演练需要覆盖哪些时段？',
    '❯ 1. 工作日白天',
    '  2. 工作日夜间',
    '  3. Type something.',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const rLeg = readAskScreen(wrapLegacy)
  assert.equal(rLeg.kind, 'question')
  assert.deepEqual(rLeg.tabs, [
    { label: '目标环境', answered: true },
    { label: '发布窗口', answered: false },
    { label: '回滚方式', answered: false },
  ])
  assert.equal(rLeg.question, '本次演练需要覆盖哪些时段？')

  // (5) Complete single-line tab bar followed by a genuine question starting with "Submit" must not swallow the question.
  const submitQuestion = [
    '────────────────────────────────────────────────────',
    '  Ask  部署区域   通知渠道   Submit',
    '  Submit the deployment plan now?',
    '  ❯ 1. 立即执行',
    '    2. 暂缓执行',
    '    3. Type something else',
    '',
    '  enter to select · esc to cancel',
  ].join('\n')
  const rSubQ = readAskScreen(submitQuestion)
  assert.equal(rSubQ.kind, 'question')
  assert.deepEqual(
    rSubQ.tabs.map((tb) => tb.label),
    ['部署区域', '通知渠道'],
  )
  assert.equal(rSubQ.question, 'Submit the deployment plan now?')

  // (6) Compact Review page with wrapped 2-line tab bar.
  const compactReviewWrapped = [
    '────────────────────────────────────────────',
    '  Ask  目标环境 ✔   发布窗口 ✔   回滚方式 ✔',
    '   Submit',
    '',
    '  目标环境: 开发集群',
    '  发布窗口: 工作日白天',
    '  回滚方式: 自动回退',
    '',
    '  ❯ 1. Submit answers',
    '    2. Cancel',
    '',
    '  enter to select · esc to cancel',
  ].join('\n')
  const rCompRev = readAskScreen(compactReviewWrapped)
  assert.equal(rCompRev.kind, 'review')
  assert.equal(rCompRev.compact, true)
  assert.equal(rCompRev.incomplete, false)
  assert.deepEqual(rCompRev.answers, [
    { question: '目标环境', answer: '开发集群' },
    { question: '发布窗口', answer: '工作日白天' },
    { question: '回滚方式', answer: '自动回退' },
  ])

  // (7) Permission prompt with "enter to confirm · esc to cancel" (e.g. WebFetch) must remain unknown to askScreen.
  const webfetchPerm = [
    '────────────────────────────────────────────',
    ' Fetch',
    '',
    '   https://example.com/',
    '',
    ' Do you want to allow Claude to fetch this',
    ' content?',
    ' ❯ 1. Yes',
    '   2. Yes, and don\'t ask again for example.com',
    '   3. No',
    '',
    ' enter to confirm · esc to cancel',
  ].join('\n')
  assert.equal(readAskScreen(webfetchPerm).kind, 'unknown', 'WebFetch permission prompt must not parse as AskUserQuestion')
})

await run('round4-breakOnlyWhitespaceAndBoundaryAndActiveTab', () => {
  const wrapDir = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', 'internal', 'convo', 'testdata', 'prompt-wrap')
  const longoptVis = readFileSync(resolve(wrapDir, '2.1.345-40x40-ask-longopt-visible.txt'), 'utf8')
  const longoptIn = JSON.parse(readFileSync(resolve(wrapDir, '2.1.345-40x40-ask-longopt-input.json'), 'utf8'))
  const sLong = readAskScreen(longoptVis)
  assert.equal(sLong.kind, 'question')
  const makeLongCall = (label0, desc0) => ({
    id: 'toolu_longopt',
    name: 'AskUserQuestion',
    asks: longoptIn.input.questions.map((q, qi) => ({
      header: q.header,
      question: q.question,
      multi: !!q.multiSelect,
      options: q.options.map((o, oi) =>
        qi === 0 && oi === 0 ? { label: label0, description: desc0 } : { label: o.label, description: o.description },
      ),
    })),
  })
  assert.equal(
    askOn(makeLongCall('In the existing PostgreSQL database next to the user tables', 'One backup covers everything'), sLong),
    0,
    'genuine longopt must match',
  )
  assert.equal(
    askOn(makeLongCall('In the existing PostgreSQL', 'database next to the user tables One backup covers everything'), sLong),
    -1,
    'shifted label/description split to row 1 must be rejected',
  )
  assert.equal(
    askOn(makeLongCall('In the existing PostgreSQL database next to the user', 'tables One backup covers everything'), sLong),
    -1,
    'shifted label/description split to row 2 must be rejected',
  )
  assert.equal(
    askOn(makeLongCall('In the existing PostgreSQL database next to the user tables One backup covers everything', ''), sLong),
    -1,
    'merged label+description must be rejected',
  )

  // Issue #1: intra-line "Use a part?" must not match "Use apart?", and active tab must bind to the active question.
  const twoCall = {
    id: 'toolu_part',
    name: 'AskUserQuestion',
    asks: [
      {
        header: 'First',
        question: 'Use a part?',
        multi: false,
        options: [
          { label: 'Alpha', description: 'First choice' },
          { label: 'Beta', description: 'Second choice' },
        ],
      },
      {
        header: 'Second',
        question: 'Use apart?',
        multi: false,
        options: [
          { label: 'Gamma', description: 'Third choice' },
          { label: 'Delta', description: 'Fourth choice' },
        ],
      },
    ],
  }
  const makeTwoScreen = (tabBar, qText, o1, d1, o2, d2) =>
    [
      '────────────────────────────────────────────────',
      tabBar,
      '',
      '  ' + qText,
      '  ❯ 1. ' + o1,
      '       ' + d1,
      '    2. ' + o2,
      '       ' + d2,
      '    3. Type something else',
      '',
      '  enter to select · esc to cancel',
    ].join('\n')

  assert.equal(
    askOn(twoCall, readAskScreen(makeTwoScreen('← ☐ Second →', 'Use a part?', 'Gamma', 'Third choice', 'Delta', 'Fourth choice'))),
    -1,
    'arrow tab Second with Q1 text and Q2 options must be rejected',
  )
  assert.equal(
    askOn(twoCall, readAskScreen(makeTwoScreen('  Ask  First   \x1b[7mSecond\x1b[0m   Submit', 'Use a part?', 'Gamma', 'Third choice', 'Delta', 'Fourth choice'))),
    -1,
    'ANSI active tab Second with Q1 text and Q2 options must be rejected',
  )
  assert.equal(
    askOn(twoCall, readAskScreen(makeTwoScreen('  Ask  First   \x1b[7mSecond\x1b[0m   Submit', 'Use a part?', 'Alpha', 'First choice', 'Beta', 'Second choice'))),
    -1,
    'ANSI active tab Second showing Q1 text and Q1 options must be rejected',
  )
  assert.equal(
    askOn(twoCall, readAskScreen(makeTwoScreen('  Ask  First   \x1b[7mSecond\x1b[0m   Submit', 'Use apart?', 'Gamma', 'Third choice', 'Delta', 'Fourth choice'))),
    1,
    'ANSI active tab Second showing genuine Q2 must match index 1',
  )
  assert.equal(
    askOn(twoCall, readAskScreen(makeTwoScreen('  Ask  \x1b[7mFirst\x1b[0m   Second   Submit', 'Use a part?', 'Alpha', 'First choice', 'Beta', 'Second choice'))),
    0,
    'ANSI active tab First showing genuine Q1 must match index 0',
  )
})

if (failures.length) {
  console.error(`askScreen: ${failures.length} test(s) failed:`)
  for (const f of failures) console.error(' -', f)
  process.exit(1)
}
console.log('askScreen: all tests passed')
