import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/sentSeen.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { pairSent, sameMessage, squeezed } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

const now = Date.parse('2026-12-02T04:00:00Z')
const laterTs = '2026-12-02T04:00:05Z'

// 1. Queued "!echo ..." matches Claude Code's logged "! echo ..." (<bash-input>).
{
  const pairs = pairSent(
    [{ id: 1, text: '!echo hello-bang && pwd', at: now, after: 10, queued: true }],
    [{ key: 11, seq: 11, ts: laterTs, text: '! echo hello-bang && pwd' }],
    new Set(),
  )
  assert.equal(pairs.length, 1)
  assert.equal(pairs[0].p.id, 1)
  assert.equal(pairs[0].s.key, 11)
  assert.equal(sameMessage(pairs[0].s.text, pairs[0].p.text), true)
}

// 2. Unqueued "!echo ..." also matches "! echo ...".
{
  const pairs = pairSent(
    [{ id: 2, text: '!echo hello-bang', at: now, after: 10, unqueued: true }],
    [{ key: 12, seq: 12, ts: laterTs, text: '! echo hello-bang' }],
    new Set(),
  )
  assert.equal(pairs.length, 1)
  assert.equal(pairs[0].s.key, 12)
}

// 3. Extra spaces or newline after "!" normalize identically.
for (const sentText of ['!  echo hi', '!\necho hi', '! echo hi', '!echo hi']) {
  const pairs = pairSent(
    [{ id: 3, text: sentText, at: now, after: 10, queued: true }],
    [{ key: 13, seq: 13, ts: laterTs, text: '! echo hi' }],
    new Set(),
  )
  assert.equal(pairs.length, 1, `sentText=${JSON.stringify(sentText)}`)
}

// 4. Long (>40 chars) queued "!..." normalizes before slicing to 40 chars.
{
  const body = 'printf "%s" "abcdefghijklmnopqrstuvwxyz0123456789_extra"'
  const pairs = pairSent(
    [{ id: 4, text: '!' + body, at: now, after: 10, queued: true }],
    [{ key: 14, seq: 14, ts: laterTs, text: '! ' + body }],
    new Set(),
  )
  assert.equal(pairs.length, 1)
  assert.equal(pairs[0].s.key, 14)
}

// 5. Queued "!echo a" does not match a different command or non-bang message.
{
  const pairs = pairSent(
    [{ id: 5, text: '!echo a', at: now, after: 10, queued: true }],
    [
      { key: 15, seq: 15, ts: laterTs, text: '! echo b' },
      { key: 16, seq: 16, ts: laterTs, text: 'echo a' },
    ],
    new Set(),
  )
  assert.equal(pairs.length, 0)
}

// 6. Queued "!echo a" skips an earlier unrelated turn and pairs with its own later turn.
{
  const pairs = pairSent(
    [{ id: 6, text: '!echo a', at: now, after: 10, queued: true }],
    [
      { key: 17, seq: 17, ts: laterTs, text: 'other message' },
      { key: 18, seq: 18, ts: laterTs, text: '! echo a' },
    ],
    new Set(),
  )
  assert.equal(pairs.length, 1)
  assert.equal(pairs[0].s.key, 18)
}

// 7. Non-queued "!echo ..." continues to pair in arrival order (unchanged).
{
  const pairs = pairSent(
    [{ id: 7, text: '!echo hello', at: now, after: 10 }],
    [{ key: 19, seq: 19, ts: laterTs, text: '! echo hello' }],
    new Set(),
  )
  assert.equal(pairs.length, 1)
  assert.equal(pairs[0].s.key, 19)
  assert.equal(sameMessage(pairs[0].s.text, pairs[0].p.text), true)
}

// 8. squeezed() itself remains unchanged.
assert.equal(squeezed('!  echo   hi '), '! echo hi')

console.log('sentSeen: all tests passed')
