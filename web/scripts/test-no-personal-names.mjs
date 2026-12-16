// Ensures test fixtures and scripts use neutral placeholder usernames in
// /home/<name>/ and /Users/<name>/ paths instead of real user accounts.
//
// Optionally set CORRAL_PRIVATE_WORDS_FILE to an external newline-delimited
// word list to check the repository for additional private terms locally.
// Matches from that file report only file path and line number.
import assert from 'node:assert/strict'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { dirname, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const repoRoot = resolve(here, '..', '..')

const SKIP_DIRS = new Set(['.git', '.brief', 'node_modules', 'dist', '__pycache__', '.cache'])
const SKIP_FILES = new Set(['LICENSE'])

const NEUTRAL_HOME_USERS = new Set([
  'a',
  'alice',
  'alice2',
  'author',
  'b',
  'bob',
  'demo',
  'dev',
  'fixture',
  'me',
  'u',
  'ubuntu',
  'user',
  'x',
])

const HOME_PATH_RX = /(?<![A-Za-z0-9._-])\/(?:home|Users)\/([A-Za-z0-9._-]+)\//g

const TEXT_EXTS = new Set([
  '.cjs',
  '.css',
  '.go',
  '.html',
  '.js',
  '.json',
  '.jsonl',
  '.md',
  '.mjs',
  '.py',
  '.sh',
  '.ts',
  '.tsx',
  '.txt',
  '.yaml',
  '.yml',
])

// Repository URLs, module paths, badges, and commit trailer lines stay allowed
// when scanning with CORRAL_PRIVATE_WORDS_FILE.
const PRIVATE_ALLOW_LINE = [
  /(?:https?:\/\/)?github\.com\/[^/\s"'`]+\/corral\b/i,
  /ghcr\.io\/[^/\s"'`]+\/corral\b/i,
  /img\.shields\.io\/[^\s"'`]+\/corral\b/i,
  /Author:|Co-Authored-By:/i,
]

function isTestOrScriptFile(rel) {
  return (
    rel.startsWith('web/scripts/') ||
    rel.startsWith('scripts/') ||
    rel.startsWith('web/test/') ||
    rel.endsWith('_test.go') ||
    rel.includes('/testdata/')
  )
}

function walk(dir, out = []) {
  for (const name of readdirSync(dir)) {
    if (SKIP_DIRS.has(name)) continue
    const full = join(dir, name)
    let st
    try {
      st = statSync(full)
    } catch {
      continue
    }
    if (st.isDirectory()) {
      walk(full, out)
    } else if (st.isFile()) {
      const rel = relative(repoRoot, full).replaceAll('\\', '/')
      if (SKIP_FILES.has(rel)) continue
      const dot = name.lastIndexOf('.')
      if (dot < 0 || !TEXT_EXTS.has(name.slice(dot))) continue
      out.push({ full, rel })
    }
  }
  return out
}

const files = walk(repoRoot)

// 1. Allowlist check for /home/<name>/ and /Users/<name>/ in test data and scripts.
const homePathHits = []
for (const { full, rel } of files) {
  if (!isTestOrScriptFile(rel)) continue
  const lines = readFileSync(full, 'utf8').split(/\r?\n/)
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]
    HOME_PATH_RX.lastIndex = 0
    for (const m of line.matchAll(HOME_PATH_RX)) {
      const user = m[1]
      if (!NEUTRAL_HOME_USERS.has(user.toLowerCase())) {
        homePathHits.push(`${rel}:${i + 1}`)
        break
      }
    }
  }
}

assert.deepEqual(
  homePathHits,
  [],
  `non-neutral /home/<user>/ or /Users/<user>/ path found in tests or scripts:\n${homePathHits.join('\n')}`,
)

// 2. Optional local private word list outside the repository.
const privateFile = (process.env.CORRAL_PRIVATE_WORDS_FILE || '').trim()
if (privateFile) {
  const words = readFileSync(privateFile, 'utf8')
    .split(/\r?\n/)
    .map((w) => w.trim())
    .filter((w) => w.length > 0 && !w.startsWith('#'))
    .map((w) => w.toLowerCase())

  if (words.length > 0) {
    const privateHits = []
    for (const { full, rel } of files) {
      const lines = readFileSync(full, 'utf8').split(/\r?\n/)
      for (let i = 0; i < lines.length; i++) {
        const line = lines[i]
        if (PRIVATE_ALLOW_LINE.some((rx) => rx.test(line))) continue
        const low = line.toLowerCase()
        if (words.some((w) => low.includes(w))) {
          privateHits.push(`${rel}:${i + 1}`)
        }
      }
    }
    assert.deepEqual(
      privateHits,
      [],
      `private word list match found at:\n${privateHits.join('\n')}`,
    )
  }
}

console.log('no personal names check: ok')
