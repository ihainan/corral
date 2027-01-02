import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/sentSeen.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { containedInMessage, matchMergedSent, matchesUntimedQueueText, pairSent, queueRows, sameMessage, sameSubmissionMessage, squeezed } = await import(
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

// 12. P0-8: Structured imagePaths confirmation for image-only messages; NEVER confirm on bare [Image #0].
{
  assert.equal(sameMessage('[Image #0]', '/workspace/demo/shot.png'), false, 'bare [Image #0] must never confirm image-only message')
  assert.equal(sameMessage('[Image #0]', '/workspace/demo/shot.png', undefined), false)
  assert.equal(sameMessage('[Image #0]', '/workspace/demo/shot.png', []), false)
  assert.equal(sameMessage('[Image #0]', '/workspace/demo/shot.png', ['/workspace/demo/shot.png']), false, 'mixed unresolved token + path must not confirm image-only')

  // Exact path count and order match succeeds (including whitespace-quoted paths).
  assert.equal(
    sameMessage('"/workspace/demo/my shot.png"\n/workspace/demo/b.webp', '"/workspace/demo/my shot.png" /workspace/demo/b.webp', [
      '/workspace/demo/my shot.png',
      '/workspace/demo/b.webp',
    ]),
    true,
  )
  // Order mismatch or path mismatch must fail.
  assert.equal(
    sameMessage('/workspace/demo/b.webp\n/workspace/demo/a.png', '/workspace/demo/a.png /workspace/demo/b.webp', [
      '/workspace/demo/b.webp',
      '/workspace/demo/a.png',
    ]),
    false,
  )
  assert.equal(
    sameMessage('/workspace/demo/other.png', '/workspace/demo/a.png', ['/workspace/demo/other.png']),
    false,
  )
  assert.equal(
    sameMessage('/workspace/demo/a.png', '/workspace/demo/a.png /workspace/demo/b.png', ['/workspace/demo/a.png']),
    false,
  )

  // Mixed text + image still works both with legacy [Image #0] and concrete imagePaths.
  assert.equal(sameMessage('[Image #0]\nexplain this', '/workspace/demo/a.png explain this'), true)
  assert.equal(
    sameMessage('"/workspace/demo/my shot.png"\nexplain this', '"/workspace/demo/my shot.png" explain this', ['/workspace/demo/my shot.png']),
    true,
  )

  // containedInMessage for merged turns: image-only requires concrete imagePaths, never bare [Image #0].
  assert.equal(containedInMessage('[Image #0]\n[Image #1]', '/workspace/demo/a.png'), false)
  assert.equal(
    containedInMessage('/workspace/demo/a.png\n/workspace/demo/b.png', '/workspace/demo/b.png', [
      '/workspace/demo/a.png',
      '/workspace/demo/b.png',
    ]),
    true,
  )
}

// 13. Round 2 (P1-6): Full merged image set comparison & 1-to-1 logged turn consumption.
{
  // Logged text contains /a.png AND /b.png while structured imagePaths only has /a.png:
  // must NOT false-match single /a.png!
  assert.equal(
    sameMessage('/workspace/demo/a.png\n/workspace/demo/b.png', '/workspace/demo/a.png', ['/workspace/demo/a.png']),
    false,
    'sameMessage must merge structured imagePaths with text image paths and reject extra /b.png',
  )
  assert.equal(
    sameMessage('/workspace/demo/a.png\n/workspace/demo/b.png', '/workspace/demo/a.png /workspace/demo/b.png', [
      '/workspace/demo/a.png',
    ]),
    true,
    'sameMessage matches when both /a.png and /b.png were sent',
  )

  // Sending /a.png twice while the log records only ONE /a.png turn:
  // pairSent consumes the first, and matchMergedSent MUST NOT consume the second!
  const waiting = [
    { id: 101, text: '/workspace/demo/a.png', at: now, after: 20 },
    { id: 102, text: '/workspace/demo/a.png', at: now + 500, after: 20 },
  ]
  const oneTurn = [{ key: 21, seq: 21, ts: laterTs, text: '/workspace/demo/a.png', imagePaths: ['/workspace/demo/a.png'] }]
  const paired = pairSent(waiting, oneTurn, new Set())
  assert.equal(paired.length, 1)
  assert.equal(paired[0].p.id, 101)
  const gone = new Set(paired.map((f) => f.p.id))
  const extra = matchMergedSent(waiting, paired, gone)
  assert.equal(extra.length, 0, 'single logged /a.png turn must NOT consume duplicate second /a.png send')

  // When a logged turn legitimately merges two queued image sends (/a.png + /b.png),
  // matchMergedSent consumes both in exact order and multiplicity, leaving any 3rd pending send intact.
  const waiting3 = [
    { id: 201, text: '/workspace/demo/a.png', at: now, after: 20 },
    { id: 202, text: '/workspace/demo/b.png', at: now + 200, after: 20 },
    { id: 203, text: '/workspace/demo/b.png', at: now + 400, after: 20 },
  ]
  const mergedTurn = [
    {
      key: 22,
      seq: 22,
      ts: laterTs,
      text: '/workspace/demo/a.png\n/workspace/demo/b.png',
      imagePaths: ['/workspace/demo/a.png', '/workspace/demo/b.png'],
    },
  ]
  const paired2 = pairSent(waiting3, mergedTurn, new Set())
  assert.equal(paired2.length, 1)
  assert.equal(paired2[0].p.id, 201)
  const gone2 = new Set(paired2.map((f) => f.p.id))
  const extra2 = matchMergedSent(waiting3, paired2, gone2)
  assert.deepEqual(
    extra2.map((x) => x.p.id),
    [201, 202],
    'exact merged turn consumes 201 and 202, leaving duplicate 203 pending',
  )
}

// 13. AGY mixed inline uploads + `.user_uploaded/uploaded_media_*` structured tray attachments:
//     reconciles BOTH the inline-pic text send AND the immediately preceding image-only sends
//     absorbed into AGY's tray, while keeping non-AGY mixed image sources strictly validated.
{
  const up1 = '/home/dev/.cache/corral/uploads/20261229-124900-3c3bae2f.png'
  const up2 = '/home/dev/.cache/corral/uploads/20261229-124905-9f8e7d6c.png'
  const up3 = '/home/dev/.cache/corral/uploads/20261229-124910-1a2b3c4d.png'
  const up4 = '/home/dev/.cache/corral/uploads/20261229-124915-5e6f7a8b.png'
  const agyTray0 = '/home/dev/.gemini/antigravity-cli/brain/conv-1/.user_uploaded/uploaded_media_0_1767012540000.png'
  const agyTray1 = '/home/dev/.gemini/antigravity-cli/brain/conv-1/.user_uploaded/uploaded_media_1_1767012545000.png'

  const waiting = [
    { id: 301, text: up1, at: now, after: 30 },
    { id: 302, text: up2, at: now + 500, after: 30 },
    { id: 303, text: `${up3} ${up4} 帮我对比一下这两张截图`, at: now + 1000, after: 30 },
  ]
  const agySub = {
    key: 31,
    seq: 31,
    ts: laterTs,
    text: `${up3} ${up4} 帮我对比一下这两张截图\n${agyTray0}\n${agyTray1}`,
    imagePaths: [up3, up4, agyTray0, agyTray1],
    inlineImagePaths: [up3, up4],
    structuredImagePaths: [agyTray0, agyTray1],
    hasMixedImageSources: true,
  }
  const paired = pairSent(waiting, [agySub], new Set())
  assert.equal(paired.length, 1, 'AGY inline + tray turn must reconcile as one merged group')
  assert.deepEqual(
    (paired[0].mergedGroup ?? [paired[0].p]).map((x) => x.id),
    [301, 302, 303],
    'AGY tray turn must reconcile both preceding image-only sends (301, 302) and the text+inline-pic send (303)',
  )
  const extra = matchMergedSent(waiting, paired, new Set())
  assert.deepEqual(
    extra.map((x) => x.p.id),
    [301, 302, 303],
    'matchMergedSent must preserve all 3 reconciled items from mergedGroup',
  )

  // Non-AGY mixed image sources MUST retain strict exact-path matching (unknown structured path must fail).
  const nonAgySub = {
    key: 32,
    seq: 32,
    ts: laterTs,
    text: `${up3} ${up4} 帮我对比一下这两张截图\n/workspace/other/unrelated.png`,
    imagePaths: [up3, up4, '/workspace/other/unrelated.png'],
    inlineImagePaths: [up3, up4],
    structuredImagePaths: ['/workspace/other/unrelated.png'],
    hasMixedImageSources: true,
  }
  const nonAgyPaired = pairSent([waiting[2]], [nonAgySub], new Set())
  assert.equal(nonAgyPaired.length, 0, 'non-AGY mixed image sources must still reject unmatched structured paths')

  // R2 P1-1: Protected waiting items (was / unknownResult / sending) MUST NEVER match
  // an unverified `.user_uploaded/uploaded_media_*` tray submission, and sameMessage /
  // sameSubmissionMessage must stay strictly concrete-path-only.
  const agyCaptionOnly = {
    key: 33,
    seq: 33,
    ts: laterTs,
    text: `compare\n${agyTray0}`,
    imagePaths: [agyTray0],
    inlineImagePaths: [],
    structuredImagePaths: [agyTray0],
  }
  assert.equal(sameMessage(agyCaptionOnly.text, `${up1} compare`, agyCaptionOnly.imagePaths), false)
  assert.equal(sameSubmissionMessage(agyCaptionOnly, `${up1} compare`), false)
  assert.equal(
    pairSent([{ id: 304, text: `${up1} compare`, at: now, after: 30, was: 'draft' }], [agyCaptionOnly], new Set()).length,
    0,
    'protected item with was must NOT reconcile via AGY tray wildcard',
  )
  assert.equal(
    pairSent([{ id: 305, text: `${up1} compare`, at: now, after: 30, unknownResult: true }], [agyCaptionOnly], new Set()).length,
    0,
    'protected item with unknownResult must NOT reconcile via AGY tray wildcard',
  )
  assert.equal(
    pairSent([{ id: 306, text: `${up1} compare`, at: now, after: 30, state: 'sending' }], [agyCaptionOnly], new Set()).length,
    0,
    'protected in-flight sending item must NOT reconcile via AGY tray wildcard',
  )

  // R2 P1-1: Plain text mentioning `.user_uploaded/uploaded_media_*` WITHOUT structuredImagePaths
  // must NOT trigger tray wildcard matching even for unprotected waiting items.
  const plainTextMention = {
    key: 34,
    seq: 34,
    ts: laterTs,
    text: `compare ${agyTray0}`,
  }
  assert.equal(
    pairSent([{ id: 307, text: `${up1} compare`, at: now, after: 30 }], [plainTextMention], new Set()).length,
    0,
    'plain text mentioning .user_uploaded/ without structuredImagePaths must NOT wildcard-match',
  )

  // Live dogfood: Unprotected `/b.png caption` + preceding image-only `/a.png` reconciles BOTH
  // when structuredImagePaths is `[tray]` AND when structuredImagePaths is `[tray, /b.png]` (duplicated).
  const wPair = [
    { id: 308, text: up1, at: now, after: 30 },
    { id: 309, text: `${up2} caption`, at: now + 500, after: 30 },
  ]
  const subTrayOnly = {
    key: 35,
    seq: 35,
    ts: laterTs,
    text: `${up2} caption\n${agyTray0}`,
    imagePaths: [up2, agyTray0],
    inlineImagePaths: [up2],
    structuredImagePaths: [agyTray0],
    hasMixedImageSources: true,
  }
  const pTrayOnly = pairSent(wPair, [subTrayOnly], new Set())
  assert.equal(pTrayOnly.length, 1)
  assert.deepEqual(
    (pTrayOnly[0].mergedGroup ?? [pTrayOnly[0].p]).map((x) => x.id),
    [308, 309],
    'unprotected /b.png caption + preceding /a.png reconciles both with structured=[tray]',
  )

  const subTrayPlusDup = {
    key: 36,
    seq: 36,
    ts: laterTs,
    text: `${up2} caption\n${agyTray0}\n${up2}`,
    imagePaths: [up2, agyTray0, up2],
    inlineImagePaths: [up2],
    structuredImagePaths: [agyTray0, up2],
    hasMixedImageSources: true,
  }
  const pTrayPlusDup = pairSent(wPair, [subTrayPlusDup], new Set())
  assert.equal(pTrayPlusDup.length, 1)
  assert.deepEqual(
    (pTrayPlusDup[0].mergedGroup ?? [pTrayPlusDup[0].p]).map((x) => x.id),
    [308, 309],
    'unprotected /b.png caption + preceding /a.png reconciles both with structured=[tray, /b.png]',
  )

  // Direct pairSent caller omitting inlineImagePaths must still enforce inline text picture paths.
  const subMissingInlineField = {
    key: 37,
    seq: 37,
    ts: laterTs,
    text: `/other/unexpected.png caption\n${agyTray0}`,
    structuredImagePaths: [agyTray0],
  }
  assert.equal(
    pairSent([{ id: 310, text: `${up1} caption`, at: now, after: 30 }], [subMissingInlineField], new Set()).length,
    0,
    'direct pairSent caller omitting inlineImagePaths must NOT ignore unexpected inline image path in sub.text',
  )

  // R3 P1-2: state='stuck' items MUST NOT be matched or absorbed via AGY `.user_uploaded/` tray count inference.
  const stuckImgThenCaption = [
    { id: 311, text: up1, at: now, after: 30, state: 'stuck' },
    { id: 312, text: `${up2} caption`, at: now + 500, after: 30 },
  ]
  const pStuckImg = pairSent(stuckImgThenCaption, [subTrayPlusDup], new Set())
  assert.equal(pStuckImg.length, 1)
  assert.deepEqual(
    (pStuckImg[0].mergedGroup ?? [pStuckImg[0].p]).map((x) => x.id),
    [312],
    'state=stuck image-only item must NOT be absorbed by AGY tray turn',
  )
  assert.equal(
    pairSent([{ id: 313, text: `${up1} compare`, at: now, after: 30, state: 'stuck' }], [agyCaptionOnly], new Set()).length,
    0,
    'state=stuck item must NOT match via AGY tray wildcard',
  )

  // Pure image-only AGY reconciliation (no caption text):
  const subPureImg1Empty = {
    key: 38,
    seq: 38,
    ts: laterTs,
    text: '',
    imagePaths: [agyTray0],
    inlineImagePaths: [],
    structuredImagePaths: [agyTray0],
  }
  const subPureImg1TrayText = {
    key: 39,
    seq: 39,
    ts: laterTs,
    text: agyTray0,
    imagePaths: [agyTray0],
    structuredImagePaths: [agyTray0],
  }
  const subPureImg2 = {
    key: 40,
    seq: 40,
    ts: laterTs,
    text: '',
    imagePaths: [agyTray0, agyTray1],
    inlineImagePaths: [],
    structuredImagePaths: [agyTray0, agyTray1],
  }

  // 1. Single pure-image send reconciles against AGY pure-image turn (text: "" or text: agyTray0)
  const pPure1a = pairSent([{ id: 320, text: up1, at: now, after: 30 }], [subPureImg1Empty], new Set())
  assert.equal(pPure1a.length, 1, 'single pure-image send must reconcile against AGY text="" tray turn')
  assert.equal(pPure1a[0].p.id, 320)

  const pPure1b = pairSent([{ id: 321, text: up1, at: now, after: 30 }], [subPureImg1TrayText], new Set())
  assert.equal(pPure1b.length, 1, 'single pure-image send must reconcile against AGY text=agyTray0 tray turn')
  assert.equal(pPure1b[0].p.id, 321)

  // 2. Single 2-image send reconciles against 2-tray-image turn and does NOT reconcile against 1-tray-image turn
  const pPure2ok = pairSent([{ id: 322, text: `${up1} ${up2}`, at: now, after: 30 }], [subPureImg2], new Set())
  assert.equal(pPure2ok.length, 1, '2-image pure send must reconcile against 2-tray AGY turn')
  assert.equal(pPure2ok[0].p.id, 322)
  assert.equal(
    pairSent([{ id: 323, text: `${up1} ${up2}`, at: now, after: 30 }], [subPureImg1Empty], new Set()).length,
    0,
    '2-image pure send must NOT reconcile against 1-tray AGY turn',
  )

  // 3. Two separate queued pure-image sends merged by AGY into ONE pure-image turn reconcile BOTH
  const pMergedPure = pairSent(
    [
      { id: 324, text: up1, at: now, after: 30 },
      { id: 325, text: up2, at: now + 300, after: 30 },
    ],
    [subPureImg2],
    new Set(),
  )
  assert.equal(pMergedPure.length, 1)
  assert.deepEqual(
    (pMergedPure[0].mergedGroup ?? [pMergedPure[0].p]).map((x) => x.id),
    [324, 325],
    'two separate queued pure-image sends must reconcile together against merged 2-tray AGY turn',
  )

  // 4. Two separate pure-image sends against ONLY ONE 1-image AGY turn reconcile ONLY the first and leave second pending
  const pOnlyFirst = pairSent(
    [
      { id: 326, text: up1, at: now, after: 30 },
      { id: 327, text: up2, at: now + 300, after: 30 },
    ],
    [subPureImg1Empty],
    new Set(),
  )
  assert.equal(pOnlyFirst.length, 1)
  assert.deepEqual(
    (pOnlyFirst[0].mergedGroup ?? [pOnlyFirst[0].p]).map((x) => x.id),
    [326],
    '1-tray AGY turn must reconcile only the first pure-image send and leave the second pending',
  )

  // 5. Protected (was, unknownResult, sending) and state='stuck' pure-image sends NEVER reconcile or merge via AGY tray count
  assert.equal(
    pairSent([{ id: 328, text: up1, at: now, after: 30, was: 'draft' }], [subPureImg1Empty], new Set()).length,
    0,
    'protected was pure-image send must NOT reconcile via AGY tray count',
  )
  assert.equal(
    pairSent([{ id: 329, text: up1, at: now, after: 30, unknownResult: true }], [subPureImg1Empty], new Set()).length,
    0,
    'protected unknownResult pure-image send must NOT reconcile via AGY tray count',
  )
  assert.equal(
    pairSent([{ id: 330, text: up1, at: now, after: 30, state: 'sending' }], [subPureImg1Empty], new Set()).length,
    0,
    'protected sending pure-image send must NOT reconcile via AGY tray count',
  )
  assert.equal(
    pairSent([{ id: 331, text: up1, at: now, after: 30, state: 'stuck' }], [subPureImg1Empty], new Set()).length,
    0,
    'state=stuck pure-image send must NOT reconcile via AGY tray count',
  )
  assert.equal(
    pairSent(
      [
        { id: 332, text: up1, at: now, after: 30 },
        { id: 333, text: up2, at: now + 300, after: 30, state: 'stuck' },
      ],
      [subPureImg2],
      new Set(),
    ).length,
    0,
    'merged pure-image group must NOT include state=stuck waiting item',
  )
  assert.equal(
    pairSent(
      [
        { id: 334, text: up1, at: now, after: 30, was: 'draft' },
        { id: 335, text: up2, at: now + 300, after: 30 },
      ],
      [subPureImg2],
      new Set(),
    ).length,
    0,
    'merged pure-image group must NOT include protected was waiting item',
  )

  // Non-AGY pure-image turn without .user_uploaded/uploaded_media_* still returns 0 matches
  const nonAgyPure = {
    key: 41,
    seq: 41,
    ts: laterTs,
    text: '',
    imagePaths: ['/other/unrelated.png'],
    inlineImagePaths: [],
    structuredImagePaths: ['/other/unrelated.png'],
  }
  assert.equal(
    pairSent([{ id: 336, text: up1, at: now, after: 30 }], [nonAgyPure], new Set()).length,
    0,
    'non-AGY unrelated pure-image path must NOT reconcile',
  )

  // Two separate individual 1-image logged turns must NOT be merged into a 2-image turn if dedicated 1:1 turns exist
  const subPureImg1b = {
    key: 42,
    seq: 42,
    ts: laterTs,
    text: '',
    imagePaths: [agyTray1],
    inlineImagePaths: [],
    structuredImagePaths: [agyTray1],
  }
  const pSeparate = pairSent(
    [
      { id: 337, text: up1, at: now, after: 30 },
      { id: 338, text: up2, at: now + 300, after: 30 },
    ],
    [subPureImg2, subPureImg1Empty, subPureImg1b],
    new Set(),
  )
  assert.equal(pSeparate.length, 2, 'separate dedicated 1-image AGY turns prevent premature 2-image merge')
  assert.deepEqual(
    pSeparate.map((m) => [m.p.id, m.s.key]),
    [
      [337, 38],
      [338, 42],
    ],
  )

  // Safety hardening: do NOT skip past an unclaimed unknownResult/was/sending item or unclaimed
  // earlier text item in FIFO queue, while still skipping state='stuck' / unqueued items sitting unsubmitted.
  assert.equal(
    pairSent(
      [
        { id: 339, text: up1, at: now, after: 30, unknownResult: true },
        { id: 340, text: up2, at: now + 100, after: 30 },
        { id: 341, text: up3, at: now + 200, after: 30 },
      ],
      [subPureImg2],
      new Set(),
    ).length,
    0,
    'must refuse ambiguous [1,2] vs [2,3] when leading pure-image item has unknownResult=true',
  )
  const pAfterStuck = pairSent(
    [
      { id: 342, text: up1, at: now, after: 30, state: 'stuck' },
      { id: 343, text: up2, at: now + 100, after: 30 },
      { id: 344, text: up3, at: now + 200, after: 30 },
    ],
    [subPureImg2],
    new Set(),
  )
  assert.equal(pAfterStuck.length, 1)
  assert.deepEqual(
    (pAfterStuck[0].mergedGroup ?? [pAfterStuck[0].p]).map((x) => x.id),
    [343, 344],
    'state=stuck leading item sits unsubmitted in composer, so [2, 3] cleanly reconciles against 2-tray AGY turn',
  )

  // R4 P1-A (1): [A (unknownResult: true, 1 pic), B (1 pic)] vs 1-tray AGY turn -> 0 matches (B must NOT bypass A!)
  assert.equal(
    pairSent(
      [
        { id: 345, text: up1, at: now, after: 30, unknownResult: true },
        { id: 346, text: up2, at: now + 100, after: 30 },
      ],
      [subPureImg1Empty],
      new Set(),
    ).length,
    0,
    '1-to-1 pure-image AGY tray match must NOT bypass leading unknownResult pure-image item',
  )

  // R4 P1-A (2): [A (1 pic), B (1 pic), C (2 pics)] vs 2-tray AGY turn -> reconciles [A, B], leaving C pending!
  const pFifoOrder = pairSent(
    [
      { id: 347, text: up1, at: now, after: 30 },
      { id: 348, text: up2, at: now + 100, after: 30 },
      { id: 349, text: `${up3} ${up1}`, at: now + 200, after: 30 },
    ],
    [subPureImg2],
    new Set(),
  )
  assert.equal(pFifoOrder.length, 1)
  assert.deepEqual(
    (pFifoOrder[0].mergedGroup ?? [pFifoOrder[0].p]).map((x) => x.id),
    [347, 348],
    '2-tray AGY turn must reconcile FIFO head [A, B] instead of jumping ahead to 2-pic item C',
  )

  // R4 P1-B: Post-reload fromSending: true items must NEVER reconcile or merge via AGY tray count
  assert.equal(
    pairSent([{ id: 350, text: up1, at: now, after: 30, fromSending: true }], [subPureImg1Empty], new Set()).length,
    0,
    'fromSending pure-image item must NOT reconcile via AGY tray count',
  )
  assert.equal(
    pairSent([{ id: 351, text: `${up1} compare`, at: now, after: 30, fromSending: true }], [agyCaptionOnly], new Set()).length,
    0,
    'fromSending text+image item must NOT reconcile via AGY tray wildcard',
  )
  assert.equal(
    pairSent(
      [
        { id: 352, text: up1, at: now, after: 30, fromSending: true },
        { id: 353, text: up2, at: now + 100, after: 30 },
      ],
      [subPureImg2],
      new Set(),
    ).length,
    0,
    'fromSending item must NOT participate in merged pure-image AGY tray group',
  )

  // R4 P1-A (3): [A (unknownResult: true, 1 pic), B (1 pic), C ("caption")] vs "caption" + [tray0] ->
  // pairs ONLY C and does NOT absorb B while uncertain pure-image A sits ahead of B!
  const subCaptionWithTray = {
    key: 43,
    seq: 43,
    ts: laterTs,
    text: `caption\n${agyTray0}`,
    imagePaths: [agyTray0],
    inlineImagePaths: [],
    structuredImagePaths: [agyTray0],
    hasMixedImageSources: true,
  }
  const pNoAbsorbBehindUncertain = pairSent(
    [
      { id: 354, text: up1, at: now, after: 30, unknownResult: true },
      { id: 355, text: up2, at: now + 100, after: 30 },
      { id: 356, text: 'caption', at: now + 200, after: 30 },
    ],
    [subCaptionWithTray],
    new Set(),
  )
  assert.equal(pNoAbsorbBehindUncertain.length, 1)
  assert.deepEqual(
    (pNoAbsorbBehindUncertain[0].mergedGroup ?? [pNoAbsorbBehindUncertain[0].p]).map((x) => x.id),
    [356],
    'caption+tray0 must pair ONLY C and must NOT absorb B while uncertain pure-image A sits ahead of B',
  )
}

console.log('sentSeen: all tests passed')
