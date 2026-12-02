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

// 3. Long message clipped to ~200 chars by backend box_draft -> still recognized.
const longMsg = 'Please inspect every single file in this repository and summarize the architecture in detail. '.repeat(4).trim()
assert.equal(
  isInterruptedReturnedDraft({
    agent: 'claude',
    bind: recent.bind,
    draft: longMsg.slice(0, 199) + '…',
    recent: { ...recent, text: longMsg },
    now,
  }),
  true,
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

console.log('interrupt draft & marker tests: ok')
