import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/sentSeen.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { matchesUntimedQueueText, pairSent, queueRows, sameMessage, squeezed } = await import(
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

// 9. Untimed truncated agy queued item (live screenshot case) pairs cleanly.
{
  const sentText = '你的问题列表和修改方案以及最后的报告，记得要让 GPT 来做 review/验收。'
  const queuedText = '你的问题列表和修改方案以及最后的报告，记得要让 GPT 来做 ...'
  const subs = queueRows([{ text: queuedText }])
  assert.equal(subs.length, 1)
  assert.ok(subs[0].key < 0 && subs[0].key >= -0x7fffffff, `expected negative untimed key, got ${subs[0].key}`)
  assert.equal(subs[0].ts, undefined)
  assert.equal(matchesUntimedQueueText(queuedText, sentText), true)
  const pairs = pairSent([{ id: 9, text: sentText, at: now, after: 10 }], subs, new Set())
  assert.equal(pairs.length, 1)
  assert.equal(pairs[0].p.id, 9)
  assert.equal(pairs[0].s.key, subs[0].key)
}

// 10. Short non-truncated untimed queue item pairs and respects beforeQueued for duplicate messages.
{
  const firstSubs = queueRows([{ text: '继续推进' }])
  assert.equal(firstSubs.length, 1)
  const firstPairs = pairSent([{ id: 10, text: '继续推进', at: now, after: 10 }], firstSubs, new Set())
  assert.equal(firstPairs.length, 1)
  assert.equal(firstPairs[0].s.key, firstSubs[0].key)

  // Second identical message sent while the first is already queued: must skip occurrence 0.
  const beforeQueued = firstSubs.map((q) => q.key)
  const stillOnePairs = pairSent(
    [{ id: 11, text: '继续推进', at: now + 1000, after: 10, beforeQueued }],
    firstSubs,
    new Set(),
  )
  assert.equal(stillOnePairs.length, 0)

  // Once occurrence 1 appears in the queue, it gets a distinct key and pairs cleanly.
  const twoSubs = queueRows([{ text: '继续推进' }, { text: '继续推进' }])
  assert.equal(twoSubs.length, 2)
  assert.equal(twoSubs[0].key, firstSubs[0].key)
  assert.notEqual(twoSubs[1].key, twoSubs[0].key)
  const secondPairs = pairSent(
    [{ id: 11, text: '继续推进', at: now + 1000, after: 10, beforeQueued }],
    twoSubs,
    new Set(),
  )
  assert.equal(secondPairs.length, 1)
  assert.equal(secondPairs[0].s.key, twoSubs[1].key)
}

// 11. Unrelated untimed queue item and slash commands must NOT pair; short truncated stub must NOT false-match.
{
  const unrelatedSubs = queueRows([{ text: '另一条完全不同的排队消息 ...' }])
  const pairs = pairSent(
    [{ id: 12, text: '你的问题列表和修改方案以及最后的报告，记得要让 GPT 来做 review/验收。', at: now, after: 10 }],
    unrelatedSubs,
    new Set(),
  )
  assert.equal(pairs.length, 0)

  // Slash command must not pair with untimed queue rows (even with matching text).
  const cmdSubs = queueRows([{ text: '/usage' }])
  assert.equal(matchesUntimedQueueText('/usage', '/usage'), false)
  const cmdPairs = pairSent([{ id: 13, text: '/usage', at: now, after: 10 }], cmdSubs, new Set())
  assert.equal(cmdPairs.length, 0)

  // Degenerate short truncated prefix (< 6 non-space chars) must not false-match.
  assert.equal(matchesUntimedQueueText('a...', 'another unrelated message'), false)
  assert.equal(matchesUntimedQueueText('测试一下…', '测试一下后面的内容'), false)
}

console.log('sentSeen: all tests passed')
