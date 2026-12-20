import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const repoRoot = join(here, '..', '..')
const casesPath = join(repoRoot, 'internal', 'convo', 'testdata', 'dialog-scope', 'cases.json')

const transpileToUrl = (src) => {
  const js = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

const wrapWidthUrl = transpileToUrl(readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'wrapWidth.ts'), 'utf8'))
const screenDecorUrl = transpileToUrl(readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'screenDecor.ts'), 'utf8'))

const menuSrc = readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'menu.ts'), 'utf8').replace(
  "'./screenDecor'",
  `'${screenDecorUrl}'`,
)
const { asksQuestion, choices, codexAsk, devinAsk, menuPromptSame, promptBlock, promptRegion } = await import(transpileToUrl(menuSrc))

const askScreenSrc = readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'askScreen.ts'), 'utf8')
  .replace("'./screenDecor'", `'${screenDecorUrl}'`)
  .replace("'./wrapWidth'", `'${wrapWidthUrl}'`)
const { diagnoseAskScreen } = await import(transpileToUrl(askScreenSrc))

const cases = JSON.parse(readFileSync(casesPath, 'utf8'))
assert.ok(cases.length >= 45, `expected >= 45 shared dialog-scope cases, got ${cases.length}`)

let checked = 0
for (const tc of cases) {
  checked++
  const got = choices(tc.screen, tc.agent)
  if (!tc.expect_ok) {
    assert.equal(got.length, 0, `${tc.name}: TS choices(${tc.agent}) unexpectedly returned ${JSON.stringify(got)}`)
    if (tc.agent === 'claude' && tc.claude_kind === 'ask') {
      const diag = diagnoseAskScreen(tc.screen)
      assert.equal(diag.screen.kind, 'unknown', `${tc.name}: diagnoseAskScreen unexpectedly returned ${JSON.stringify(diag)}`)
    }
    if (tc.agent === 'devin') {
      assert.equal(devinAsk(tc.screen), null, `${tc.name}: devinAsk unexpectedly matched stale/non-active screen`)
    }
    continue
  }

  assert.equal(
    got.length,
    tc.labels.length,
    `${tc.name}: TS option count ${got.length} != expected ${tc.labels.length} (${JSON.stringify(got)})`,
  )
  for (let i = 0; i < tc.labels.length; i++) {
    const base = (got[i].rawLabel ?? got[i].label).split('\t')[0]
    const raw = tc.agent === 'codex' ? base.trim() : base.replace(/\s+/g, ' ').trim()
    assert.equal(raw, tc.labels[i], `${tc.name}: option[${i}] rawLabel mismatch`)
    if (tc.agent === 'agy' && got[i].keys === undefined) {
      assert.equal(got[i].key, String(i + 1), `${tc.name}: agy option[${i}] must map to direct digit key`)
    } else {
      assert.ok(Array.isArray(got[i].keys) && got[i].keys.at(-1) === 'enter', `${tc.name}: option[${i}] must end with enter`)
    }
  }
  if (tc.agent === 'agy' && got[tc.selected].keys === undefined) {
    assert.equal(got[tc.selected].key, String(tc.selected + 1), `${tc.name}: selected agy option ${tc.selected} must map to direct digit key`)
  } else {
    assert.deepEqual(got[tc.selected].keys, ['enter'], `${tc.name}: selected option ${tc.selected} must map to ['enter']`)
  }

  for (const bad of tc.forbidden_substrings ?? []) {
    for (let i = 0; i < got.length; i++) {
      assert.equal(got[i].label.includes(bad), false, `${tc.name}: option[${i}] leaked chat history ${JSON.stringify(bad)}`)
      assert.equal((got[i].rawLabel ?? '').includes(bad), false, `${tc.name}: option[${i}].rawLabel leaked chat history ${JSON.stringify(bad)}`)
    }
  }

  // Verify changing chat history above the active dialog does NOT change menuPromptSame.
  if (tc.forbidden_substrings?.length) {
    let mutated = tc.screen
    for (const bad of tc.forbidden_substrings) {
      mutated = mutated.replaceAll(bad, `${bad}_CHANGED`)
    }
    if (mutated !== tc.screen && tc.agent !== 'devin') {
      assert.equal(
        menuPromptSame(tc.screen, mutated, tc.agent),
        true,
        `${tc.name}: menuPromptSame(${tc.agent}) must ignore chat history changes above the active dialog`,
      )
    }
  }

  if (tc.agent === 'claude' && tc.claude_kind === 'perm') {
    const pb = promptBlock(tc.screen)
    assert.ok(pb, `${tc.name}: promptBlock must parse Claude permission dialog`)
    const pbText = `${pb.head}\n${pb.lines.join('\n')}\n${pb.question ?? ''}`
    for (const bad of tc.forbidden_substrings ?? []) {
      assert.equal(pbText.includes(bad), false, `${tc.name}: promptBlock leaked chat history ${JSON.stringify(bad)}`)
    }
    for (const req of tc.required_subject_substrings ?? []) {
      assert.equal(pbText.includes(req), true, `${tc.name}: promptBlock missing required ${JSON.stringify(req)}: ${pbText}`)
    }
  }

  if (tc.agent === 'claude' && tc.claude_kind === 'ask') {
    const reg = promptRegion(tc.screen)
    assert.equal(reg.found, true, `${tc.name}: promptRegion must find active AskUserQuestion`)
    const regText = reg.lines.join('\n')
    for (const bad of tc.forbidden_substrings ?? []) {
      assert.equal(regText.includes(bad), false, `${tc.name}: promptRegion leaked chat history ${JSON.stringify(bad)}`)
    }
    assert.equal(asksQuestion(tc.screen), true, `${tc.name}: asksQuestion must be true`)
    const diag = diagnoseAskScreen(tc.screen)
    assert.equal(diag.screen.kind, 'question', `${tc.name}: diagnoseAskScreen failed (${JSON.stringify(diag.reason)})`)
    assert.equal(diag.screen.options.length, tc.labels.length, `${tc.name}: askScreen option count mismatch`)
    assert.equal(diag.screen.options.findIndex((o) => o.cursor), tc.selected, `${tc.name}: askScreen selected index mismatch`)
    for (let i = 0; i < tc.labels.length; i++) {
      assert.equal(diag.screen.options[i].label, tc.labels[i], `${tc.name}: askScreen option[${i}] mismatch`)
    }
    for (const bad of tc.forbidden_substrings ?? []) {
      assert.equal(diag.screen.question.includes(bad), false, `${tc.name}: askScreen question leaked chat history ${JSON.stringify(bad)}`)
    }
  }

  if (tc.agent === 'codex') {
    const cx = codexAsk(tc.screen)
    assert.ok(cx, `${tc.name}: codexAsk must parse active bottom Codex dialog`)
    if (tc.codex_kind) {
      assert.equal(cx.kind, tc.codex_kind, `${tc.name}: codexAsk kind mismatch`)
    }
    if (tc.codex_q_index) {
      assert.equal(cx.index, tc.codex_q_index, `${tc.name}: codexAsk question index mismatch`)
      assert.equal(cx.total, tc.codex_q_total, `${tc.name}: codexAsk question total mismatch`)
    }
    const serialized = JSON.stringify(cx)
    for (const bad of tc.forbidden_substrings ?? []) {
      assert.equal(serialized.includes(bad), false, `${tc.name}: codexAsk leaked chat history ${JSON.stringify(bad)}: ${serialized}`)
    }
    for (const req of tc.required_subject_substrings ?? []) {
      if (tc.codex_kind === 'question' && /^Questions?\s+\d+\/\d+$/i.test(req)) continue
      assert.equal(serialized.includes(req), true, `${tc.name}: codexAsk missing required ${JSON.stringify(req)}: ${serialized}`)
    }
  }

  if (tc.agent === 'devin') {
    const dv = devinAsk(tc.screen)
    assert.ok(dv, `${tc.name}: devinAsk must parse active bottom Devin dialog`)
    assert.equal(dv.selected, tc.selected, `${tc.name}: devinAsk selected mismatch`)
    for (const bad of tc.forbidden_substrings ?? []) {
      const joined = `${dv.title}\n${dv.lines.join('\n')}`
      assert.equal(joined.includes(bad), false, `${tc.name}: devinAsk leaked chat history ${JSON.stringify(bad)}`)
    }
  }
}

// Claude plan mode with "Ready to code?" mentioned in chat history above an active
// permission dialog must NOT misclassify the permission dialog as a plan dialog.
{
  const chatMentionsPlan = [
    '❯ Earlier Claude asked "Ready to code?" after drafting the plan.',
    '● Understood, running the check command first.',
    '',
    '────────────────────────────────────────────────────────────',
    'Bash command',
    '  git status',
    '',
    'Do you want to proceed?',
    '❯ 1. Yes',
    '  2. No',
    '',
    'Esc to cancel · Tab to amend',
  ].join('\n')
  const diag = diagnoseAskScreen(chatMentionsPlan)
  assert.notEqual(diag.screen.kind, 'plan', 'chat history mentioning "Ready to code?" must not misclassify a Bash permission prompt as plan')
}

console.log(`dialog scope parity tests (${checked} shared cases + plan guard): ok`)
