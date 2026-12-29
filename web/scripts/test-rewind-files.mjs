import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/rewindFiles.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  isEditTool,
  rewindFileBase,
  rewindEditedFiles,
  formatRewindFiles,
  rewindDialogState,
  shouldWarnRewindDraft,
  stashRewindDraft,
  composeRewindDraft,
  canRewindUserEntry,
  mergeResendDraft,
  REWIND_FILES_MAX_SHOWN,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

// 1. Edit tool identification
for (const name of ['Write', 'Edit', 'MultiEdit', 'NotebookEdit']) {
  assert.equal(isEditTool(name), true, `${name} should be an edit tool`)
}
for (const name of ['Bash', 'Read', 'Grep', 'Glob', 'Agent', 'Task', '']) {
  assert.equal(isEditTool(name), false, `${name} must not be an edit tool`)
}

// 2. Basename extraction
assert.equal(rewindFileBase('/home/user/proj/sub/b.txt'), 'b.txt')
assert.equal(rewindFileBase('a.txt'), 'a.txt')
assert.equal(rewindFileBase('/a/b/c.txt/'), 'c.txt')
assert.equal(rewindFileBase('C:\\repo\\sub\\d.ts'), 'd.ts')
assert.equal(rewindFileBase(''), '')

// 3. Extracting edited files strictly after target user message
const entries = [
  { seq: 1, rev: 1, id: 'u1', role: 'user', parts: [{ kind: 'text', text: 'first' }] },
  {
    seq: 2,
    rev: 1,
    id: 'a1',
    role: 'assistant',
    parts: [{ kind: 'tool', tool: { name: 'Write', detail: '/repo/before.txt', done: true } }],
  },
  { seq: 3, rev: 1, id: 'u2', role: 'user', parts: [{ kind: 'text', text: 'second' }] },
  {
    seq: 4,
    rev: 1,
    id: 'a2',
    role: 'assistant',
    parts: [
      { kind: 'tool', tool: { name: 'Write', detail: '/repo/a.txt', done: true } },
      { kind: 'tool', tool: { name: 'Edit', detail: '/repo/sub/b.txt', done: true } },
      // Errored edit must be excluded
      { kind: 'tool', tool: { name: 'Edit', detail: '/repo/failed.txt', done: true, error: true } },
      // Bash file edits must be excluded (Claude Code Rewind does not undo Bash changes)
      {
        kind: 'tool',
        tool: { name: 'Bash', detail: 'echo hi > bash.txt', done: true, files: [{ path: '/repo/bash.txt', add: 1 }] },
      },
      // Read tool must be excluded
      { kind: 'tool', tool: { name: 'Read', detail: '/repo/read.txt', done: true } },
    ],
  },
  // Already-gone entry must be ignored
  {
    seq: 5,
    rev: 2,
    id: 'a2-gone',
    role: 'assistant',
    gone: true,
    parts: [{ kind: 'tool', tool: { name: 'Write', detail: '/repo/gone.txt', done: true } }],
  },
  { seq: 6, rev: 1, id: 'u3', role: 'user', parts: [{ kind: 'text', text: 'third' }] },
  {
    seq: 7,
    rev: 1,
    id: 'a3',
    role: 'assistant',
    parts: [
      // Duplicate path deduplicated
      { kind: 'tool', tool: { name: 'MultiEdit', detail: '/repo/a.txt', done: true } },
      { kind: 'tool', tool: { name: 'NotebookEdit', detail: '/repo/nb/demo.ipynb', done: true } },
    ],
  },
]

// Rewinding to u2 includes edits from both turn 2 and turn 3, excludes before/failed/bash/read/gone
assert.deepEqual(rewindEditedFiles(entries, 'u2'), [
  { path: '/repo/a.txt', name: 'a.txt' },
  { path: '/repo/sub/b.txt', name: 'b.txt' },
  { path: '/repo/nb/demo.ipynb', name: 'demo.ipynb' },
])

// Rewinding to u3 includes only turn 3 edits
assert.deepEqual(rewindEditedFiles(entries, 'u3'), [
  { path: '/repo/a.txt', name: 'a.txt' },
  { path: '/repo/nb/demo.ipynb', name: 'demo.ipynb' },
])

// Same basename in different directories counts as distinct paths (matching Claude Code)
const dupNameEntries = [
  { seq: 1, rev: 1, id: 'u1', role: 'user', parts: [{ kind: 'text', text: 'first' }] },
  {
    seq: 2,
    rev: 1,
    id: 'a1',
    role: 'assistant',
    parts: [
      { kind: 'tool', tool: { name: 'Write', detail: '/repo/a.txt', done: true } },
      { kind: 'tool', tool: { name: 'Write', detail: '/repo/src/b.txt', done: true } },
      { kind: 'tool', tool: { name: 'Write', detail: '/repo/src/c.txt', done: true } },
      { kind: 'tool', tool: { name: 'Write', detail: '/repo/test/b.txt', done: true } },
      // Same full path edited again does NOT double-count
      { kind: 'tool', tool: { name: 'Edit', detail: '/repo/src/b.txt', done: true } },
    ],
  },
]
const dupFiles = rewindEditedFiles(dupNameEntries, 'u1')
assert.equal(dupFiles.length, 4)
assert.deepEqual(
  dupFiles.map((f) => f.path),
  ['/repo/a.txt', '/repo/src/b.txt', '/repo/src/c.txt', '/repo/test/b.txt'],
)
const dupFmt = formatRewindFiles(dupFiles)
assert.equal(dupFmt.total, 4)
assert.equal(dupFmt.more, 0)
assert.deepEqual(
  dupFmt.shown.map((f) => f.label),
  ['a.txt', 'src/b.txt', 'c.txt', 'test/b.txt'],
)

// Unknown or gone target returns empty list
assert.deepEqual(rewindEditedFiles(entries, 'missing'), [])
assert.deepEqual(rewindEditedFiles(entries, ''), [])

// Turn with only Bash/Read has no restorable code files
const noEditEntries = [
  { seq: 1, rev: 1, id: 'u1', role: 'user', parts: [{ kind: 'text', text: 'run test' }] },
  {
    seq: 2,
    rev: 1,
    id: 'a1',
    role: 'assistant',
    parts: [
      { kind: 'tool', tool: { name: 'Bash', detail: 'rm tmp', done: true, files: [{ path: '/repo/tmp' }] } },
      { kind: 'tool', tool: { name: 'Write', detail: '/repo/err.txt', done: true, error: true } },
    ],
  },
]
assert.deepEqual(rewindEditedFiles(noEditEntries, 'u1'), [])

// 4. File list formatting, truncation, and duplicate basename disambiguation
assert.equal(REWIND_FILES_MAX_SHOWN, 5)
const sevenFiles = [
  { path: '/repo/a.txt', name: 'a.txt' },
  { path: '/repo/src/index.ts', name: 'index.ts' },
  { path: '/repo/web/index.ts', name: 'index.ts' },
  { path: '/repo/c.go', name: 'c.go' },
  { path: '/repo/d.go', name: 'd.go' },
  { path: '/repo/e.go', name: 'e.go' },
  { path: '/repo/f.go', name: 'f.go' },
]
const fmt = formatRewindFiles(sevenFiles)
assert.equal(fmt.total, 7)
assert.equal(fmt.more, 2)
assert.deepEqual(fmt.shown, [
  { label: 'a.txt', path: '/repo/a.txt' },
  { label: 'src/index.ts', path: '/repo/src/index.ts' },
  { label: 'web/index.ts', path: '/repo/web/index.ts' },
  { label: 'c.go', path: '/repo/c.go' },
  { label: 'd.go', path: '/repo/d.go' },
])

const fmtSmall = formatRewindFiles(sevenFiles.slice(0, 2))
assert.equal(fmtSmall.total, 2)
assert.equal(fmtSmall.more, 0)
assert.deepEqual(fmtSmall.shown, [
  { label: 'a.txt', path: '/repo/a.txt' },
  { label: 'index.ts', path: '/repo/src/index.ts' },
])

// 5. Confirmation dialog mode, warning body, and danger button state
// No edited files: option hidden, forced to conversation-only, non-danger
assert.deepEqual(rewindDialogState('conversation', 0), {
  hasCodeOption: false,
  mode: 'conversation',
  danger: false,
  bodyKey: 'rewind.confirmBody',
  confirmKey: 'rewind.confirmTitle',
})
assert.deepEqual(rewindDialogState('code', 0), {
  hasCodeOption: false,
  mode: 'conversation',
  danger: false,
  bodyKey: 'rewind.confirmBody',
  confirmKey: 'rewind.confirmTitle',
})

// With edited files, default conversation-only mode: option shown, non-danger
assert.deepEqual(rewindDialogState('conversation', 2), {
  hasCodeOption: true,
  mode: 'conversation',
  danger: false,
  bodyKey: 'rewind.confirmBody',
  confirmKey: 'rewind.confirmTitle',
})

// With edited files, code restore selected: danger mode + code warning + danger confirm button
assert.deepEqual(rewindDialogState('code', 2), {
  hasCodeOption: true,
  mode: 'code',
  danger: true,
  bodyKey: 'rewind.confirmCodeBody',
  confirmKey: 'rewind.confirmCode',
})

// 6. Unsent composer draft preservation across rewind (007)
assert.equal(shouldWarnRewindDraft('', 'old message'), false)
assert.equal(shouldWarnRewindDraft('   \n  ', 'old message'), false)
assert.equal(shouldWarnRewindDraft('same text', 'same text'), false)
assert.equal(shouldWarnRewindDraft('unsent new prompt', 'old message'), true)
assert.equal(stashRewindDraft('', 'old message'), null)
assert.equal(stashRewindDraft('   ', 'old message'), null)
assert.equal(stashRewindDraft('old message', 'old message'), null)
assert.equal(stashRewindDraft('unsent new prompt', 'old message'), 'unsent new prompt')

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
for (const key of [
  'rewind.draftReplaceNote',
  'rewind.draftReplaced',
  'rewind.restoreDraft',
  'rewind.missingImages1',
  'rewind.missingImages',
  'rewind.err.target_mismatch',
  'rewind.err.confirm_mismatch',
]) {
  assert.equal(i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))?.length, 2, `expected zh and en for ${key}`)
}

// 7. Rewind draft composition with restored image labels and image-only rewind eligibility
assert.equal(composeRewindDraft('hello world', []), 'hello world')
assert.equal(composeRewindDraft('hello world', ['[图片 1]']), '[图片 1] hello world')
assert.equal(composeRewindDraft('hello world', ['[图片 1]', '[图片 2]']), '[图片 1] [图片 2] hello world')
assert.equal(composeRewindDraft('', ['[图片 1]']), '[图片 1] ')
assert.equal(composeRewindDraft('', ['[图片 1]', '[图片 2]']), '[图片 1] [图片 2] ')
assert.equal(composeRewindDraft('', []), '')

assert.equal(canRewindUserEntry({ id: 'u1', parts: [{ kind: 'image', path: '/a.png' }] }, ''), true)
assert.equal(canRewindUserEntry({ id: 'u1', no_rewind: true, parts: [{ kind: 'image', path: '/a.png' }] }, ''), false)
assert.equal(canRewindUserEntry({ id: 'u1', no_rewind: true, parts: [{ kind: 'text', text: 'hi' }] }, 'hi'), false)
assert.equal(canRewindUserEntry({ id: 'u1', parts: [{ kind: 'text', text: 'hi' }] }, 'hi'), true)
assert.equal(canRewindUserEntry({ id: 'u1', parts: [] }, '   '), false)
assert.equal(canRewindUserEntry({ id: 'u1', mid: true, parts: [{ kind: 'image' }] }, ''), false)
assert.equal(canRewindUserEntry({ id: 'u1', gone: true, parts: [{ kind: 'image' }] }, ''), false)
assert.equal(canRewindUserEntry({ id: '', parts: [{ kind: 'image' }] }, ''), false)

// 8. onResend deduplication (Round 2 item 10 + Round 3 item 9)
assert.equal(mergeResendDraft('', '[文件 1-abc] 看文件'), '[文件 1-abc] 看文件')
assert.equal(mergeResendDraft('[文件 1-abc] 看文件', '[文件 1-abc] 看文件'), '[文件 1-abc] 看文件')
assert.equal(mergeResendDraft('[文件 1-abc] 看文件 ', '[文件 1-abc] 看文件', '[文件 1-abc] 看文件 '), '[文件 1-abc] 看文件 ')
assert.equal(mergeResendDraft('备注\n[文件 1-abc] 看文件', '[文件 1-abc] 看文件'), '备注\n[文件 1-abc] 看文件')
assert.equal(mergeResendDraft('apple', 'a'), 'apple\na')
assert.equal(mergeResendDraft('other draft', '[文件 1-abc] 看文件'), 'other draft\n[文件 1-abc] 看文件')
// Round 3 item 9 + Round 4 item 5: preserve leading indentation, strip trailing blank lines,
// and deduplicate ALL generated zh-CN / en attachment labels ([图片 1-xxx], [Picture 1-xxx], [文件 …], [File …]).
assert.equal(mergeResendDraft('return value', '    return value'), 'return value\n    return value')
assert.equal(mergeResendDraft('    return value', 'return value'), '    return value\nreturn value')
assert.equal(mergeResendDraft('    return value', '    return value'), '    return value')
assert.equal(mergeResendDraft('fn()\n    return value\nend', '    return value'), 'fn()\n    return value\nend')
// Trailing newline on raw message must not cause duplicate append when user adds another line.
assert.equal(mergeResendDraft('[图片 1-abc123] 说明\n补充', '[图片 1-abc123] 说明\n'), '[图片 1-abc123] 说明\n补充')
assert.equal(mergeResendDraft('说明\n补充', '说明\n'), '说明\n补充')
assert.equal(mergeResendDraft('return value', '    return value\n'), 'return value\n    return value\n')
// Generated [图片 1-xxx] and [Picture 1-xxx] labels must not be duplicated.
assert.equal(mergeResendDraft('[图片 1-abc123] 已有草稿', '[图片 1-abc123] 新内容'), '[图片 1-abc123] 已有草稿\n新内容')
assert.equal(mergeResendDraft('[Picture 1-abc123] existing', '[Picture 1-abc123] extra'), '[Picture 1-abc123] existing\nextra')
assert.equal(mergeResendDraft('[Picture 1-abc123] existing', '[Picture 1-abc123] '), '[Picture 1-abc123] existing')
// Trailing space on uploaded attachment label must not break matching or duplicate the attachment.
assert.equal(mergeResendDraft('[文件 1-abc] \n补充说明', '[文件 1-abc] '), '[文件 1-abc] \n补充说明')
assert.equal(mergeResendDraft('[文件 1-abc] \n补充说明', '[文件 1-abc]'), '[文件 1-abc] \n补充说明')
assert.equal(mergeResendDraft('[图片 #1-abc: a.png] \n补充说明', '[图片 #1-abc: a.png] '), '[图片 #1-abc: a.png] \n补充说明')
assert.equal(mergeResendDraft('[图片 #1-abc: a.png] 补充说明', '[图片 #1-abc: a.png] '), '[图片 #1-abc: a.png] 补充说明')
assert.equal(mergeResendDraft('[图片 #1-abc: a.png] 已有草稿', '[图片 #1-abc: a.png] 新内容'), '[图片 #1-abc: a.png] 已有草稿\n新内容')
// Uncertain substring match must append rather than silently drop.
assert.equal(mergeResendDraft('hello world', 'hello'), 'hello world\nhello')
// Single source of truth: attach.tsx must reuse the label pattern from rewindFiles.ts (no duplicate regex).
{
  const attachSrc = readFileSync(fileURLToPath(new URL('../src/terminal/attach.tsx', import.meta.url)), 'utf8')
  assert.match(attachSrc, /from '\.\/rewindFiles'/, 'attach.tsx must reuse attachment label pattern from rewindFiles.ts')
}

// Both target_mismatch and confirm_mismatch explain manual terminal fallback (Esc twice),
// and missingImages copy mentions host removal or replacement.
for (const pat of [/按两次 Esc/, /press Esc twice/i, /已被替换/, /has been replaced/i]) {
  assert.match(i18nSrc, pat, `expected rewind i18n copy matching ${pat}`)
}

// 9. Batch attachment registration does not evict earlier restored images when cache is at ATTACHED_MAX (Round 2 item 11)
{
  const sendTextSrc = readFileSync(fileURLToPath(new URL('../src/terminal/sendText.ts', import.meta.url)), 'utf8')
  const sendTextJs = ts.transpileModule(sendTextSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const sendTextUrl = `data:text/javascript;base64,${Buffer.from(sendTextJs).toString('base64')}`
  const storageStub = `data:text/javascript;base64,${Buffer.from('export const AUTH_EVENT = "auth"; export const storageUser = () => 1; export const userStorageKey = (k, u) => u == null ? k : `corral.u.${u}.${k}`; export const session = { get: () => null, set: () => {}, remove: () => {} }; export const local = { get: () => null, set: () => {}, remove: () => {} };').toString('base64')}`
  const leaveGuardStub = `data:text/javascript;base64,${Buffer.from('export const registerDraftCheck = () => {};').toString('base64')}`
  const draftsSrc = readFileSync(fileURLToPath(new URL('../src/terminal/drafts.ts', import.meta.url)), 'utf8')
    .replaceAll("'../storage'", JSON.stringify(storageStub))
    .replaceAll("'../leaveGuard'", JSON.stringify(leaveGuardStub))
    .replaceAll("'./sendText'", JSON.stringify(sendTextUrl))
  const draftsJs = ts.transpileModule(draftsSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const draftsMod = await import(`data:text/javascript;base64,${Buffer.from(draftsJs).toString('base64')}`)
  // Fill ATTACHED_MAX (200) entries, all referenced in active drafts so none are evictable.
  const pinnedLabels = []
  for (let i = 0; i < 200; i++) {
    const a = draftsMod.keepAttached(
      { send: `/tmp/old-${i}.png`, path: `/tmp/old-${i}.png`, name: `old-${i}.png`, image: true, host: 1 },
      (n) => `[图片 ${n}]`,
    )
    pinnedLabels.push(a.label)
  }
  draftsMod.keepDraft('agents pinned', pinnedLabels.join(' '))
  // Register 2 restored images A and B together before writing them to a draft.
  const restored = draftsMod.keepAttachedBatch([
    {
      item: { send: '/tmp/restored-a.png', path: '/tmp/restored-a.png', name: 'restored-a.png', image: true, host: 1 },
      label: (n) => `[图片 ${n}]`,
    },
    {
      item: { send: '/tmp/restored-b.png', path: '/tmp/restored-b.png', name: 'restored-b.png', image: true, host: 1 },
      label: (n) => `[图片 ${n}]`,
    },
  ])
  assert.equal(restored.length, 2)
  const composed = composeRewindDraft('check both', restored.map((a) => a.label))
  const found = draftsMod.attachedIn(composed)
  assert.deepEqual(
    found.map((a) => a.path),
    ['/tmp/restored-a.png', '/tmp/restored-b.png'],
    'both batch-registered restored images must remain in cache without evicting the first',
  )
}

console.log('rewindFiles: all tests passed')
