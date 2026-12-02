import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const src = readFileSync(fileURLToPath(new URL('../src/terminal/interruptDraft.ts', import.meta.url)), 'utf8')
const js = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const { isInterruptedReturnedDraft, shouldShowLocalInterruptNote } = await import(
  `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
)

const now = 1_700_000_000_000
const recent = { bind: 'w1:p1 100 200 s1', text: '请帮我分析一下这个仓库的架构并列出关键模块', at: now - 3000, afterSeq: 5 }

// 1. Exact returned message on Claude Code right after interrupt -> suppress DraftCard & auto-clear.
assert.equal(
  isInterruptedReturnedDraft({ agent: 'claude', bind: recent.bind, draft: recent.text, recent, now }),
  true,
)

// 2. Whitespace/newline normalized match -> still recognized.
assert.equal(
  isInterruptedReturnedDraft({
    agent: 'claude',
    bind: recent.bind,
    draft: 'line one line two',
    recent: { ...recent, text: 'line one\n  line two' },
    now,
  }),
  true,
)

// 3. User-edited drafts (shortened prefix >=80 chars) and truncated drafts must NOT be auto-cleared.
const longMsg = 'Please inspect every single file in this repository and summarize the architecture in detail. '.repeat(4).trim()
const editedPrefix = 'preserved prefix '.repeat(6)
assert.equal(
  isInterruptedReturnedDraft({
    agent: 'claude',
    bind: recent.bind,
    draft: editedPrefix,
    recent: { ...recent, text: editedPrefix + 'old suffix' },
    now,
  }),
  false,
  'user-edited shortened prefix must NOT be auto-cleared',
)
assert.equal(
  isInterruptedReturnedDraft({
    agent: 'claude',
    bind: recent.bind,
    draft: longMsg.slice(0, 199) + '…',
    truncated: true,
    recent: { ...recent, text: longMsg },
    now,
  }),
  false,
  'truncated draft must NOT be auto-cleared (edits past 200 chars cannot be verified)',
)

// 4. Different unsent text in input box -> must NOT be auto-cleared (keep DraftCard).
assert.equal(
  isInterruptedReturnedDraft({ agent: 'claude', bind: recent.bind, draft: 'some other draft typed in terminal', recent, now }),
  false,
)

// 5. Expired window (>25s) or different bind or non-Claude -> must NOT suppress.
assert.equal(
  isInterruptedReturnedDraft({ agent: 'claude', bind: recent.bind, draft: recent.text, recent, now: now + 30000 }),
  false,
)
assert.equal(
  isInterruptedReturnedDraft({ agent: 'claude', bind: 'other-bind', draft: recent.text, recent, now }),
  false,
)
assert.equal(
  isInterruptedReturnedDraft({ agent: 'codex', bind: recent.bind, draft: recent.text, recent, now }),
  false,
)

// 6. Local "[Request interrupted by user]" marker shows only when not working and log lacks one.
assert.equal(
  shouldShowLocalInterruptNote({
    bind: recent.bind,
    recent,
    entries: [{ seq: 5, role: 'user', parts: [{ text: recent.text }] }],
    working: false,
  }),
  true,
)
assert.equal(
  shouldShowLocalInterruptNote({
    bind: recent.bind,
    recent,
    entries: [{ seq: 5, role: 'user', parts: [{ text: recent.text }] }],
    working: true,
  }),
  false,
)
assert.equal(
  shouldShowLocalInterruptNote({
    bind: recent.bind,
    recent,
    entries: [
      { seq: 5, role: 'user', parts: [{ text: recent.text }] },
      { seq: 6, role: 'note', parts: [{ text: '[Request interrupted by user]' }] },
    ],
    working: false,
  }),
  false,
)
assert.equal(
  shouldShowLocalInterruptNote({
    bind: recent.bind,
    recent,
    entries: [
      { seq: 5, role: 'user', parts: [{ text: recent.text }] },
      { seq: 6, role: 'user', parts: [{ text: 'next prompt' }] },
    ],
    working: false,
  }),
  false,
)

// 7. Early interrupt before Claude outputs anything: user message arrives in log
//    slightly after press('stop') (seq > afterSeq), turn withdrawn (no assistant reply,
//    no interrupt note) -> MUST still show local "[Request interrupted by user]" note.
assert.equal(
  shouldShowLocalInterruptNote({
    bind: 'w1:p1 100 200 real-uuid-1234',
    recent: { bind: 'w1:p1 100 200 00000000-0000-0000-0000-000000000000', text: 'do something slow', at: now - 1500, afterSeq: 0 },
    entries: [{ seq: 1, role: 'user', parts: [{ text: 'do something slow' }] }],
    working: false,
  }),
  true,
  'withdrawn early-interrupted turn with lone user message must show interrupted note',
)
// Normal completed turn (assistant reply arrived after interrupt) -> must NOT show interrupted note.
assert.equal(
  shouldShowLocalInterruptNote({
    bind: recent.bind,
    recent: { ...recent, text: 'do something slow', afterSeq: 4 },
    entries: [
      { seq: 5, role: 'user', parts: [{ text: 'do something slow' }] },
      { seq: 6, role: 'assistant', parts: [{ text: 'Done!' }] },
    ],
    working: false,
  }),
  false,
  'normal completed turn with assistant reply must NOT show interrupted note',
)

console.log('interrupt draft & marker tests: ok')
