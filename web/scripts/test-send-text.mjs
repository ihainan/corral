import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const sendTextPath = fileURLToPath(new URL('../src/terminal/sendText.ts', import.meta.url))
const sendTextSrc = readFileSync(sendTextPath, 'utf8')
const { outputText: sendTextJS } = ts.transpileModule(sendTextSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { MAX_SEND_TEXT, utf8ByteLength, normalizeSendText, expandLabelsNormalized, normalizeInlineText, needsPasteNormalize } = await import(
  `data:text/javascript;base64,${Buffer.from(sendTextJS).toString('base64')}`
)

const apiURL = `data:text/javascript;base64,${Buffer.from(
  'export class ApiError extends Error { constructor(status, code, message, extra = {}) { super(message); this.status = status; this.code = code; this.extra = extra } }',
).toString('base64')}`
const corraldURL = `data:text/javascript;base64,${Buffer.from('export const isCorraldUnknownResult = () => false').toString('base64')}`
const sendTextURL = `data:text/javascript;base64,${Buffer.from(sendTextJS).toString('base64')}`

const screenDecorSrc = readFileSync(fileURLToPath(new URL('../src/terminal/screenDecor.ts', import.meta.url)), 'utf8')
const { outputText: screenDecorJS } = ts.transpileModule(screenDecorSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const screenDecorURL = `data:text/javascript;base64,${Buffer.from(screenDecorJS).toString('base64')}`

const menuSrc = readFileSync(fileURLToPath(new URL('../src/terminal/menu.ts', import.meta.url)), 'utf8').replace(
  "'./screenDecor'",
  `'${screenDecorURL}'`,
)
const { outputText: menuJS } = ts.transpileModule(menuSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const menuURL = `data:text/javascript;base64,${Buffer.from(menuJS).toString('base64')}`

const codexAnswerSrc = readFileSync(fileURLToPath(new URL('../src/terminal/codexAnswer.ts', import.meta.url)), 'utf8')
const codexAnswerJS = ts
  .transpileModule(codexAnswerSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  .outputText.replace(/from ['"]\.\/menu['"]/g, `from ${JSON.stringify(menuURL)}`)
  .replace(/from ['"]\.\.\/api['"]/g, `from ${JSON.stringify(apiURL)}`)
  .replace(/from ['"]\.\.\/corraldLogic['"]/g, `from ${JSON.stringify(corraldURL)}`)
  .replace(/from ['"]\.\/sendText['"]/g, `from ${JSON.stringify(sendTextURL)}`)
const { codexAnswerWith, NotAsShown: CodexNotAsShown, Unsure } = await import(
  `data:text/javascript;base64,${Buffer.from(codexAnswerJS).toString('base64')}`
)
const { ApiError } = await import(apiURL)

const busyCodePath = fileURLToPath(new URL('../src/terminal/busyCode.ts', import.meta.url))
const busyCodeSrc = readFileSync(busyCodePath, 'utf8')
const { outputText: busyCodeJS } = ts.transpileModule(busyCodeSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { NOTHING_PRESSED, isNothingPressedCode } = await import(
  `data:text/javascript;base64,${Buffer.from(busyCodeJS).toString('base64')}`
)

// 1. Shared cross-language test fixture (exact same cases as Go TestNormalizeSendTextSharedCases).
const fixturePath = fileURLToPath(new URL('../../internal/web/testdata/send_text_cases.json', import.meta.url))
const cases = JSON.parse(readFileSync(fixturePath, 'utf8'))
assert.ok(Array.isArray(cases) && cases.length >= 10, 'shared fixture must contain at least 10 cases')

for (const tc of cases) {
  const got = normalizeSendText(tc.input)
  assert.equal(got, tc.normalized, `${tc.name}: normalizeSendText mismatch`)
  assert.equal(got.trim() !== '', tc.valid, `${tc.name}: valid (non-blank) mismatch`)
  assert.equal(normalizeSendText(got), got, `${tc.name}: normalizeSendText must be idempotent`)
}

// 2. Additional unit checks on MAX_SEND_TEXT, normalizeInlineText, and needsPasteNormalize.
assert.equal(MAX_SEND_TEXT, 100 << 10)
assert.equal(normalizeInlineText('非常抱歉。\u2028目前\x1b\t继续'), '非常抱歉。 目前 继续')
assert.equal(normalizeInlineText('a\r\nb\vc\fd\u0085e\u2029f\x7f\u009bg'), 'a b c d e fg')
assert.equal(needsPasteNormalize('plain text\r\nline 2\tindented'), false)
assert.equal(needsPasteNormalize('非常抱歉。\u2028目前'), true)
assert.equal(needsPasteNormalize('a\u2029b'), true)
assert.equal(needsPasteNormalize('a\vb'), true)
assert.equal(needsPasteNormalize('a\fb'), true)
assert.equal(needsPasteNormalize('a\u0085b'), true)
assert.equal(needsPasteNormalize('a\x1b[201~b'), true)
assert.equal(needsPasteNormalize('a\x7fb'), true)
assert.equal(needsPasteNormalize('a\u009bb'), true)

// 3. NOTHING_PRESSED classifies the new 400 text error codes as nothing pressed.
assert.ok(NOTHING_PRESSED.includes('text_invalid'))
assert.ok(NOTHING_PRESSED.includes('text_too_long'))
assert.equal(isNothingPressedCode('text_invalid'), true)
assert.equal(isNothingPressedCode('text_too_long'), true)

// 4. Refusal mapping (the shared send path used by the composer, review comments
//    and broadcast) & i18n coverage (both zh-CN and en).
const chatSrc = readFileSync(fileURLToPath(new URL('../src/terminal/conversationSend.ts', import.meta.url)), 'utf8')
const agentsChatOnly = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.equal([...agentsChatOnly.matchAll(/convo\.err\.other/g)].length, 0, 'AgentsChat must use the shared refusal mapping, not its own convo.err.other')
assert.ok(chatSrc.includes("if (e.code === 'text_invalid') return t('convo.err.textInvalid')"), 'text_invalid must map to convo.err.textInvalid')
assert.ok(chatSrc.includes("if (e.code === 'text_too_long') return t('convo.err.textTooLong')"), 'text_too_long must map to convo.err.textTooLong')
assert.ok(chatSrc.includes("if (e.code === 'bad_request') return t('convo.err.badRequest')"), 'bad_request must map to convo.err.badRequest')
assert.ok(chatSrc.includes("if (e.code === 'unsupported') return t('convo.err.unsupported')"), 'unsupported must map to convo.err.unsupported')
assert.ok(chatSrc.includes("if (e.code === 'host_error') return t('convo.err.other')"), 'host_error must map to convo.err.other')

// convo.err.other must ONLY be referenced for host_error.
const otherRefs = [...chatSrc.matchAll(/convo\.err\.other/g)]
assert.equal(otherRefs.length, 1, 'convo.err.other must only be used once (for host_error)')

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const locales = i18nSrc.split('\n}\n')
assert.ok(locales.length >= 2, 'i18n.ts must contain zh-CN and en locales')

for (const key of [
  'convo.err.textInvalid',
  'convo.err.textTooLong',
  'convo.err.badRequest',
  'convo.err.unsupported',
  'convo.err.other',
  'error.text_invalid',
  'error.text_too_long',
]) {
  assert.ok(locales[0].includes(`'${key}':`), `zh-CN missing i18n key ${key}`)
  assert.ok(locales[1].includes(`'${key}':`), `en missing i18n key ${key}`)
}

// 5. Regression test (Issue 1): length limit must be checked AFTER normalization
//    by UTF-8 byte length (matching Go maxSendText), never pre-normalization char length.
{
  const emptyLabels = new Map()
  // 102400 'x' + ESC (102401 raw chars, 102400 normalized bytes) -> MUST be accepted.
  const withEsc = 'x'.repeat(MAX_SEND_TEXT) + '\x1b'
  const gotEsc = expandLabelsNormalized(withEsc, emptyLabels, MAX_SEND_TEXT)
  assert.equal(gotEsc, 'x'.repeat(MAX_SEND_TEXT))
  assert.equal(utf8ByteLength(gotEsc), MAX_SEND_TEXT)

  // 102399 'x' + CRLF (102401 raw chars, 102400 normalized bytes) -> MUST be accepted.
  const withCRLF = 'x'.repeat(MAX_SEND_TEXT - 1) + '\r\n'
  const gotCRLF = expandLabelsNormalized(withCRLF, emptyLabels, MAX_SEND_TEXT)
  assert.equal(gotCRLF, 'x'.repeat(MAX_SEND_TEXT - 1) + '\n')
  assert.equal(utf8ByteLength(gotCRLF), MAX_SEND_TEXT)

  // 51200 * ('a' + U+2028): 102400 raw chars, 204800 raw UTF-8 bytes, 102400 normalized bytes -> MUST be accepted.
  const withU2028 = 'a\u2028'.repeat(MAX_SEND_TEXT / 2)
  const gotU2028 = expandLabelsNormalized(withU2028, emptyLabels, MAX_SEND_TEXT)
  assert.equal(gotU2028, 'a\n'.repeat(MAX_SEND_TEXT / 2))
  assert.equal(utf8ByteLength(gotU2028), MAX_SEND_TEXT)

  // Previously saved paste holding 102399 'x' + CRLF -> MUST expand and accept.
  const pastes = new Map([['[粘贴 1]', 'x'.repeat(MAX_SEND_TEXT - 1) + '\r\n']])
  const gotPaste = expandLabelsNormalized('[粘贴 1]', pastes, MAX_SEND_TEXT)
  assert.equal(gotPaste, 'x'.repeat(MAX_SEND_TEXT - 1) + '\n')

  // Cross-chunk CR + LF across a label boundary -> single LF; CR + NUL + LF -> two LFs.
  assert.equal(expandLabelsNormalized('a\r[p]', new Map([['[p]', '\nb']]), MAX_SEND_TEXT), 'a\nb')
  assert.equal(expandLabelsNormalized('a\r[p]\nb', new Map([['[p]', '\x00\x1b']]), MAX_SEND_TEXT), 'a\n\nb')

  // Exact UTF-8 byte boundary with multi-byte CJK (34133 * 3 + 1 = 102400 OK; +2 = 102401 rejected).
  const cjkExact = '中'.repeat(34133) + 'a'
  assert.equal(utf8ByteLength(cjkExact), MAX_SEND_TEXT)
  assert.equal(expandLabelsNormalized(cjkExact, emptyLabels, MAX_SEND_TEXT), cjkExact)
  assert.equal(expandLabelsNormalized('中'.repeat(34133) + 'ab', emptyLabels, MAX_SEND_TEXT), null)

  // AgentsChat.tsx must use the normalized byte-capped expanders (not raw expandPastes/expandForClaude).
  assert.ok(chatSrc.includes('expandForClaudeNormalized(opts.rawText, MAX_SEND_TEXT)'), 'the send path must use expandForClaudeNormalized')
  assert.ok(chatSrc.includes('expandPastesNormalized(opts.rawText, MAX_SEND_TEXT)'), 'the send path must use expandPastesNormalized')
  assert.ok(chatSrc.includes('unsendable(opts.rawText, opts.hostId, ATTACH_LABEL, MAX_SEND_TEXT, true)'), 'the send path must pass normalized=true to unsendable')
  assert.ok(agentsChatOnly.includes('prepareConversationSendText('), 'AgentsChat must send through the shared prepareConversationSendText')
}

// 6. Regression test (Issue 2): Codex request_user_input reply normalization and
//    handling of text_invalid / text_too_long without locking the input or showing "cursor moved".
{
  const makeCodexScreen = (cursor) => {
    const cur = (n) => (cursor === n ? '› ' : '  ')
    return [
      'Question 1/1 (1 unanswered)',
      'Which database should we use?',
      `${cur(1)}1. PostgreSQL`,
      `${cur(2)}2. SQLite`,
      `${cur(3)}3. None of the above`,
      'enter to submit answer | esc to interrupt',
    ].join('\n')
  }

  // 6a. codexAnswerWith normalizes U+2028 and strips ESC before sending the reply text.
  {
    let cur = 1
    const sentBodies = []
    const target = {
      key: 'cx-1',
      agent: 'codex',
      screen: async () => ({ text: makeCodexScreen(cur), digest: `d${cur}` }),
      reply: async (body) => {
        sentBodies.push(body)
        if ('keys' in body && body.keys[0] === 'down') cur++
      },
    }
    await codexAnswerWith(target, { text: makeCodexScreen(1), digest: 'd1' }, 3, 'alpha\u2028beta\x1b', () => true)
    assert.equal(sentBodies.length, 3, 'should press down twice then send normalized text')
    assert.deepEqual(sentBodies[0].keys, ['down'])
    assert.deepEqual(sentBodies[1].keys, ['down'])
    assert.equal(sentBodies[2].text, 'alpha beta', 'Codex reply text must be normalized before sending')
  }

  // 6b. When server rejects with text_invalid / text_too_long AFTER cursor moved,
  //     codexAnswerWith must propagate ApiError (NOT Unsure / "cursor moved").
  for (const code of ['text_invalid', 'text_too_long']) {
    let cur = 1
    const target = {
      key: 'cx-2',
      agent: 'codex',
      screen: async () => ({ text: makeCodexScreen(cur), digest: `d${cur}` }),
      reply: async (body) => {
        if ('keys' in body && body.keys[0] === 'down') {
          cur++
          return
        }
        throw new ApiError(400, code, code)
      },
    }
    await assert.rejects(
      () => codexAnswerWith(target, { text: makeCodexScreen(1), digest: 'd1' }, 3, 'some words', () => true),
      (err) => err instanceof ApiError && err.code === code && !(err instanceof Unsure),
      `codexAnswerWith must propagate ${code} ApiError rather than throwing Unsure`,
    )
  }

  // 6c. Control-only / separator-only words fail immediately with text_invalid before pressing any arrow keys.
  {
    let calls = 0
    const target = {
      key: 'cx-3',
      agent: 'codex',
      screen: async () => ({ text: makeCodexScreen(1), digest: 'd1' }),
      reply: async () => {
        calls++
      },
    }
    await assert.rejects(
      () => codexAnswerWith(target, { text: makeCodexScreen(1), digest: 'd1' }, 3, '\x1b\u2028\u009b ', () => true),
      (err) => err instanceof ApiError && err.code === 'text_invalid',
    )
    assert.equal(calls, 0, 'empty-after-normalization words must not press any arrow keys')
  }

  // 6d. ReplyDialog.tsx (both ReplyDialog and InlineReply) must normalize cxWords,
  //     normalize onChange, and never lock input / show own.codexMoved on text_invalid / text_too_long.
  const replySrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
  assert.equal(/cxWords\s*=\s*cxq && !cxStuck \? text\.trim\(\)/.test(replySrc), false, 'ReplyDialog/InlineReply must not compute cxWords from raw text.trim()')
  const cxCleanMatches = [...replySrc.matchAll(/const cleanText = normalizeInlineText\(text\)\.trim\(\)\n\s*const cxWords = cxq && !cxStuck \? cleanText : ''/g)]
  assert.equal(cxCleanMatches.length, 2, 'Both ReplyDialog and InlineReply must compute cxWords via normalizeInlineText')
  // (A 4xx is a refusal: nothing was sent, so input unlocks; a 5xx may have been sent and keeps it locked.)
  const textErrMatches = [...replySrc.matchAll(/e instanceof ApiError && e\.status >= 400 && e\.status < 500\)/g)]
  assert.equal(textErrMatches.length, 3, 'ReplyDialog codexOwn, InlineReply amend, and InlineReply codexOwn must unlock input on 4xx refusals (text_invalid, text_too_long, menu_unreadable) only')

  // 6e. Review 3 Finding 4: codexAnswerWith must abort with NotAsShown ("screen
  //     changed, reload") if instance_id changes after the intermediate arrow key,
  //     and codexQuestionKey must not collapse internal whitespace so swapped
  //     "release candidate" / "release  candidate" options never share a key.
  {
    const screenA = [
      'Questions 1/1',
      'Which release?',
      '› 1. release candidate',
      '  2. release  candidate',
      '  tab to add notes | enter to submit answer',
    ].join('\n')
    const screenBSwapped = [
      'Questions 1/1',
      'Which release?',
      '  1. release  candidate',
      '› 2. release candidate',
      '  tab to add notes | enter to submit answer',
    ].join('\n')
    const screenBSameText = [
      'Questions 1/1',
      'Which release?',
      '  1. release candidate',
      '› 2. release  candidate',
      '  tab to add notes | enter to submit answer',
    ].join('\n')

    for (const [label, afterScreen] of [
      ['swapped_spaces_new_id', screenBSwapped],
      ['same_text_new_id', screenBSameText],
    ]) {
      const sentBodies = []
      const target = {
        key: `cx-r3-f4-${label}`,
        agent: 'codex',
        screen: async () => ({ text: afterScreen, digest: 'dB', instance_id: 'call_B' }),
        reply: async (body) => {
          sentBodies.push(body)
        },
      }
      await assert.rejects(
        () => codexAnswerWith(target, { text: screenA, digest: 'dA', instance_id: 'call_A' }, 2, 'ship it', () => true),
        (err) => err instanceof CodexNotAsShown,
        `${label}: codexAnswerWith must abort with NotAsShown when instance_id changes from call_A to call_B`,
      )
      assert.equal(sentBodies.length, 1, `${label}: must NOT submit text after instance_id changed`)
      assert.equal(sentBodies[0].instance_id, 'call_A')
      assert.deepEqual(sentBodies[0].keys, ['down'])
    }
  }

  // 6f. Review 4 regression 1: codexAnswerWith must succeed when the same
  //     question rewraps after `down` (e.g. pane narrowed so "directory" wraps
  //     onto the next line while call_A and cursor position remain valid).
  {
    const wideScreen = [
      'Questions 1/1',
      'Which destination?',
      '› 1. Archive to the staging directory',
      '  2. None of the above',
      '  tab to add notes | enter to submit answer',
    ].join('\n')
    const narrowAfterDown = [
      'Questions 1/1',
      'Which destination?',
      '  1. Archive to the staging',
      '     directory',
      '› 2. None of the above',
      '  tab to add notes | enter to submit answer',
    ].join('\n')
    const sentBodies = []
    const target = {
      key: 'cx-r4-rewrap-note',
      agent: 'codex',
      screen: async () => ({ text: narrowAfterDown, digest: 'dNarrow', instance_id: 'call_A' }),
      reply: async (body) => {
        sentBodies.push(body)
      },
    }
    await codexAnswerWith(target, { text: wideScreen, digest: 'dWide', instance_id: 'call_A' }, 2, 'archive note', () => true)
    assert.equal(sentBodies.length, 2, 'rewrapped same question must send down and then submit note text')
    assert.deepEqual(sentBodies[0], { digest: 'dWide', instance_id: 'call_A', keys: ['down'], once: true })
    assert.deepEqual(sentBodies[1], { digest: 'dNarrow', instance_id: 'call_A', text: 'archive note', once: true })
  }
}

console.log(`sendText: ${cases.length} shared cases + unit/refusal/i18n/boundary/codex-reply tests passed`)
