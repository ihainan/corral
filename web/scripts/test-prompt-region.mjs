// The approval card shows only the prompt itself, cut from real Claude Code
// screens (internal/convo/testdata/prompt-wrap): from the rule that opens the
// prompt to its key-hint line, with no chat history above it and no input box or
// status bar below it.
import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const repoRoot = join(here, '..', '..')
const screensDir = join(repoRoot, 'internal', 'convo', 'testdata', 'prompt-wrap')
const opts = { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } }
const toUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

const decorUrl = toUrl(ts.transpileModule(readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'screenDecor.ts'), 'utf8'), opts).outputText)
const menuSrc = readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'menu.ts'), 'utf8').replace("'./screenDecor'", `'${decorUrl}'`)
const { promptRegionLines, promptRegion, choices, asksQuestion, question, textCols } = await import(toUrl(ts.transpileModule(menuSrc, opts).outputText))

const HINT = /\besc to (?:cancel|interrupt|go back)\b|\benter to (?:select|confirm|submit)\b/i
const RULE = /^─{10,}\s*$/
const files = readdirSync(screensDir).filter((f) => f.endsWith('-visible.txt')).sort()
assert.ok(files.length >= 60, `expected the captured prompt screens, got ${files.length}`)

const statusTail = (cols) =>
  ['', '─'.repeat(cols), '❯ ', '─'.repeat(cols), '  ⏵⏵ accept edits on · alice@dev ~/work (main) · ctx 41%', '  ? for shortcuts'].join('\n')

let checked = 0
for (const f of files) {
  const screen = readFileSync(join(screensDir, f), 'utf8').replace(/\s+$/, '')
  if (!HINT.test(screen)) continue
  const cols = Math.max(...screen.split('\n').map((l) => [...l].length))
  const region = promptRegionLines(screen)
  assert.ok(region.length > 0, `${f}: empty region`)
  const lines = screen.split('\n')
  if (lines.some((l) => RULE.test(l))) {
    assert.match(region[0], RULE, `${f}: region must start at the prompt's rule, got ${JSON.stringify(region[0])}`)
  } else {
    // A prompt taller than the screen: its opening rule has scrolled away, so
    // the card starts at the top of the screen.
    assert.equal(region[0], lines[0], `${f}: a clipped prompt must start at the top of the screen`)
  }
  // (A narrow screen wraps the hint: "… · Esc to" over "cancel".)
  assert.match(region.slice(-2).join(' '), HINT, `${f}: region must end at the key hint, got ${JSON.stringify(region.at(-1))}`)
  assert.ok(!region.some((l) => /^❯ case |^\s*Running /.test(l)), `${f}: chat history above the prompt leaked into the card`)
  // The same prompt with Claude Code's input box and status bar drawn under it.
  const withStatus = promptRegionLines(screen + statusTail(cols))
  assert.deepEqual(withStatus, region, `${f}: input box or status bar leaked into the card`)
  checked++
}
assert.ok(checked >= 60, `only ${checked} screens had a prompt`)

// Text inside the prompt that looks like its parts must not move its ends: a
// command line reading like a key hint, an option whose description does, and
// a "❯" line between rules in the command.
{
  const f = files.find((n) => n.includes('2.1.345-90x40-bash-short'))
  const screen = readFileSync(join(screensDir, f), 'utf8').replace(/\s+$/, '')
  const region = promptRegionLines(screen)
  const box = screen.split('\n').findIndex((l) => l.trim() === 'make deploy')
  assert.ok(box > 0, 'bash-short has its command line')
  const lines = screen.split('\n')
  // (Claude Code draws the command one column in, so its rules are indented.)
  const fake = [...lines.slice(0, box), ' esc to cancel', ' ' + '─'.repeat(40), ' ❯ ', ' ' + '─'.repeat(40), ...lines.slice(box)].join('\n')
  const got = promptRegionLines(fake)
  assert.equal(got.at(-1), region.at(-1), 'a hint-like line in the command must not end the prompt')
  assert.equal(got[0], region[0], 'the prompt still starts at its rule')
  assert.ok(got.includes(' ❯ '), 'the command text stays in the card')
  const opt = lines.findIndex((l) => /^\s+2\. /.test(l))
  const withDesc = [...lines.slice(0, opt + 1), '      enter to select', ...lines.slice(opt + 1)].join('\n')
  assert.equal(promptRegionLines(withDesc).at(-1), region.at(-1), 'an option reading like a hint must not end the prompt')
  assert.ok(promptRegion(screen).found, 'a prompt is found')
  assert.ok(!promptRegion('just some output\nmore output').found, 'no prompt on a plain screen')
}

// Footers Claude Code draws with keys of more than one word must still end the
// prompt there, so the status bar under them stays out of the card.
{
  const f = files.find((n) => n.includes('2.1.345-90x40-bash-short'))
  const lines = readFileSync(join(screensDir, f), 'utf8').replace(/\s+$/, '').split('\n')
  const foot = lines.findIndex((l) => /esc to cancel/i.test(l))
  for (const hint of ['Enter to select · Tab/Arrow keys to navigate · Esc to cancel', 'Esc to cancel · Tab to amend · ctrl+x r to report unwanted prompt']) {
    const screen = [...lines.slice(0, foot), '  ' + hint].join('\n')
    const cols = Math.max(...lines.map((l) => [...l].length))
    assert.equal(promptRegionLines(screen + statusTail(cols)).at(-1), '  ' + hint, `footer ${JSON.stringify(hint)} must end the prompt`)
  }
  // On a narrow screen the footer wraps after a key of more than one word: its
  // second row is still the footer. (At 44 columns "report" no longer fits.)
  {
    const nf = files.find((n) => n.includes('2.1.345-44x40-bash-short'))
    const nl = readFileSync(join(screensDir, nf), 'utf8').replace(/\s+$/, '').split('\n')
    const nfoot = nl.findIndex((l) => /esc to cancel/i.test(l))
    const narrowTail = ['', '─'.repeat(44), '❯ ', '─'.repeat(44), '  ? for shortcuts'].join('\n')
    const screen = [...nl.slice(0, nfoot), ' Esc to cancel · Tab to amend · ctrl+x r to', ' report unwanted prompt'].join('\n')
    const reg = promptRegion(screen + '\n' + narrowTail)
    assert.equal(reg.found, true, 'a wrapped multi-word footer still finds the prompt')
    assert.match(reg.lines[0], RULE, 'a wrapped multi-word footer still starts at the rule')
    assert.equal(reg.lines.at(-1), ' report unwanted prompt', 'a wrapped multi-word footer keeps its second row')
  }
  // A whole footer with room to spare does not go on to the line under it.
  {
    const screen = [...lines.slice(0, foot), '  Enter to select · Esc to cancel', '  Working tree clean'].join('\n')
    assert.equal(promptRegionLines(screen).at(-1), '  Enter to select · Esc to cancel', 'a status line under a whole footer is not more of it')
  }
  // With no footer on the screen, a "❯" line between rules drawn inside the
  // command (indented, narrower) is the command's text, not the input box.
  const noFoot = lines.slice(0, foot)
  const box = noFoot.findIndex((l) => l.trim() === 'make deploy')
  const fake = [...noFoot.slice(0, box + 1), ' ' + '─'.repeat(30), ' ❯ x', ' ' + '─'.repeat(30), ...noFoot.slice(box + 1)]
  const got = promptRegionLines(fake.join('\n'))
  assert.ok(got.includes(' ❯ x'), 'a "❯" between rules inside the command must stay in the card')
  assert.equal(got.at(-1), noFoot.at(-1), 'the prompt without a footer keeps its last line')
}

// Single-question multi-select ("space to toggle · esc to cancel"), narrow
// single-select ("enter to select · esc to cancel"), wrapped footers (2- and
// 3-line), Review pages (classic and compact), and wrapped tab bars.
{
  // (1) Real single-question multi-select with │-wrapped question and Submit row.
  for (const name of ['2.1.345-40x40-ask-mixed-b-visible.txt', '2.1.345-52x40-ask-mixed-b-visible.txt']) {
    const screen = readFileSync(join(screensDir, name), 'utf8').replace(/\s+$/, '')
    const cols = Math.max(...screen.split('\n').map((l) => [...l].length))
    const reg = promptRegion(screen)
    assert.equal(reg.found, true, `${name}: prompt must be found`)
    assert.match(reg.lines[0], RULE, `${name}: must start at the prompt rule`)
    assert.equal(reg.lines.at(-1), '  space to toggle · esc to cancel', `${name}: must end at key hint`)
    assert.ok(!reg.lines.some((l) => /Who should be able to see|case ask-mixed-b/.test(l)), `${name}: chat history must not leak`)
    assert.deepEqual(promptRegionLines(screen + statusTail(cols)), reg.lines, `${name}: status bar must not leak`)
    assert.equal(asksQuestion(screen), true, `${name}: asksQuestion must be true`)
    const opts = choices(screen, 'claude')
    assert.equal(opts.length, 4, `${name}: must parse 3 checkbox options + Submit`)
    assert.equal(opts[3].label, 'Submit', `${name}: 4th option must be Submit`)
    assert.equal(opts[0].label, '[ ] 写进 .env（推荐）', `${name}: option 1 label must stay separate from its description`)
    assert.ok(opts[0].desc && opts[0].desc.includes('与现有密钥放在一起'), `${name}: option 1 description must be preserved`)

    // Narrow wrapped multi-select footer: "space to toggle · esc to" / "cancel".
    const wrappedLines = screen.split('\n')
    wrappedLines.splice(-1, 1, '  space to toggle · esc to', '  cancel')
    const wrapped = wrappedLines.join('\n')
    const wReg = promptRegion(wrapped + statusTail(cols))
    assert.equal(wReg.found, true, `${name} wrapped footer: prompt must be found`)
    assert.match(wReg.lines[0], RULE, `${name} wrapped footer: must start at rule`)
    assert.equal(wReg.lines.at(-1), '  cancel', `${name} wrapped footer: must keep second hint row`)
  }

  // (2) Narrow single-select ("enter to select · esc to cancel" and "←/→ to switch · enter to select · esc to cancel").
  for (const name of ['2.1.345-40x40-ask-two-visible.txt', '2.1.341-60x40-ask-two-visible.txt']) {
    const screen = readFileSync(join(screensDir, name), 'utf8').replace(/\s+$/, '')
    assert.equal(asksQuestion(screen), true, `${name}: asksQuestion must be true`)
    const opts = choices(screen, 'claude')
    assert.deepEqual(
      opts.map((o) => o.label),
      ['Bark', '邮件', 'Type something else'],
      `${name}: option labels must not absorb descriptions`,
    )
    assert.equal(opts[0].desc, '推送到 iPhone', `${name}: option 1 description must be preserved`)
  }

  // (3) Wrapped 2-line and 3-line AskUserQuestion footers and "n to add notes".
  const baseAsk = [
    '❯ earlier chat message',
    '● Done.',
    '',
    '────────────────────────────────────────────',
    '  Ask  目标环境   发布窗口   回滚方式',
    '   Submit',
    '  本次演练先在哪个环境执行？',
    '  ❯ 1. 开发集群',
    '       先在开发环境验证流程',
    '    2. 预发集群',
    '       在预发环境做全量演练',
    '    3. Type something else',
    '',
  ]
  const footerVariants = [
    ['  enter to select · esc to cancel'],
    ['  Enter to select · Tab/Arrow keys to', '  navigate · Esc to cancel'],
    ['  Enter to select · Tab/Arrow keys to', '  navigate · Tab to switch', '  questions · Esc to cancel'],
    ['  Enter to select · ↑/↓ to navigate ·', '  Esc to cancel'],
    ['  Enter to select · ↑/↓ to navigate', '  · Esc to cancel'],
    ['  Enter to select · ↑/↓ to navigate · n to add notes · Esc to cancel'],
  ]
  for (const foot of footerVariants) {
    const w = Math.max(44, ...foot.map((l) => textCols(l)))
    const ask = baseAsk.map((l) => (RULE.test(l) ? '─'.repeat(w) : l))
    const screen = [...ask, ...foot].join('\n')
    const reg = promptRegion(screen + statusTail(w))
    assert.equal(reg.found, true, `wrapped tab + footer ${JSON.stringify(foot)}: must be found`)
    assert.match(reg.lines[0], RULE, `wrapped tab + footer ${JSON.stringify(foot)}: must start at rule`)
    assert.equal(reg.lines.at(-1), foot.at(-1), `wrapped tab + footer ${JSON.stringify(foot)}: must keep last footer row`)
    assert.ok(!reg.lines.some((l) => /earlier chat message/.test(l)), `wrapped tab + footer ${JSON.stringify(foot)}: must drop chat history`)
  }
  // question() must not swallow a wrapped tab bar when no blank line precedes the question.
  assert.equal(
    question([...baseAsk, '  enter to select · esc to cancel'].join('\n')),
    '本次演练先在哪个环境执行？',
    'question() must stop at a wrapped tab bar even without a blank line',
  )

  // (4) Compact Review page with wrapped 2-line tab bar and Classic Review page with wrapped footer.
  const compactReviewWrapped = [
    '❯ earlier turn',
    '● Done.',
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
    '  enter to select · esc to',
    '  cancel',
  ].join('\n')
  const crReg = promptRegion(compactReviewWrapped + statusTail(44))
  assert.equal(crReg.found, true, 'compact review with wrapped tab bar must be found')
  assert.match(crReg.lines[0], RULE, 'compact review must start at rule')
  assert.equal(crReg.lines.at(-1), '  cancel', 'compact review must keep wrapped footer second row')
  assert.ok(!crReg.lines.some((l) => /earlier turn/.test(l)), 'compact review must drop chat history')

  const classicReviewWrapped = [
    '❯ earlier turn',
    '────────────────────────────────────────────────────────────',
    '←  ☒ A  ☒ B  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    ' │ ● Question one?',
    '   → Yes',
    '',
    '❯ 1. Submit answers',
    '  2. Cancel',
    '',
    'Enter to select · Tab/Arrow keys to',
    'navigate · Esc to cancel',
    '───────────────────────────────────────── my-session ─',
  ].join('\n')
  const clReg = promptRegion(classicReviewWrapped)
  assert.equal(clReg.found, true, 'classic review with wrapped footer must be found')
  assert.match(clReg.lines[0], RULE, 'classic review must start at rule')
  assert.equal(clReg.lines.at(-1), 'navigate · Esc to cancel', 'classic review must end at wrapped footer and drop titled bottom rule')
}

// Emoji drawn as one character take two columns, however many code points.
assert.equal(textCols('👨‍👩‍👧'), 2, 'a ZWJ family is two columns')
assert.equal(textCols('👍🏽'), 2, 'a skin-toned emoji is two columns')
assert.equal(textCols('❤️'), 2, 'an emoji with the variation selector is two columns')
assert.equal(textCols('ab中'), 4, 'plain and CJK text unchanged')
assert.equal(textCols('a☀\u200d'), 2, 'a joiner with nothing after it joins nothing')
assert.equal(textCols('a☀\u200d\u0301'), 2, 'a joiner and an accent join no emoji')
console.log(`prompt region: ${checked} screens ok`)
