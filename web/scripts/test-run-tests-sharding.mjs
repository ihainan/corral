import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { discoverTestFiles, parseShardSpec, planTestShards } from './testShardPlanner.mjs'

const scriptsDir = dirname(fileURLToPath(import.meta.url))
const runTestsPath = join(scriptsDir, 'run-tests.mjs')
const allFiles = discoverTestFiles(scriptsDir)

assert.ok(allFiles.length >= 20, `expected test-*.mjs files in ${scriptsDir}, got ${allFiles.length}`)
assert.ok(allFiles.includes('test-run-tests-sharding.mjs'), 'self test must be discovered')

// 1. N=4 partition covers every test-*.mjs exactly once with zero overlap/omission,
//    each shard is lexicographically sorted, and --list-shard matches the planner.
const shards = planTestShards(scriptsDir, 4, allFiles)
assert.equal(shards.length, 4, 'expected 4 shards')

const seen = new Set()
const cliUnion = []
for (let i = 0; i < 4; i++) {
  const s = shards[i]
  assert.equal(s.index, i)
  const sortedCopy = [...s.files].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
  assert.deepEqual(s.files, sortedCopy, `shard ${i} files must be sorted lexicographically`)

  for (const name of s.files) {
    assert.equal(seen.has(name), false, `duplicate test file across shards: ${name}`)
    seen.add(name)
  }

  const cliRes = spawnSync(process.execPath, [runTestsPath, `--list-shard=${i}/4`], { encoding: 'utf8' })
  assert.equal(cliRes.status, 0, `--list-shard=${i}/4 failed: ${cliRes.stderr}`)
  const cliFiles = cliRes.stdout.trim().split('\n').filter(Boolean)
  assert.deepEqual(cliFiles, s.files, `--list-shard=${i}/4 output must match planTestShards`)
  cliUnion.push(...cliFiles)
}

assert.equal(seen.size, allFiles.length, `shard union count ${seen.size} != total ${allFiles.length}`)
assert.deepEqual([...seen].sort(), allFiles, 'shard union must equal exact set of test-*.mjs files')
assert.deepEqual([...cliUnion].sort(), allFiles, 'CLI --list-shard union must equal exact set of test-*.mjs files')

// 2. Heavy test byte-size balance across 4 shards.
const totalHeavyBytes = shards.reduce((sum, s) => sum + s.heavyBytes, 0)
assert.ok(totalHeavyBytes > 0, 'expected non-zero heavy test bytes')
const avgHeavyBytes = totalHeavyBytes / 4
const maxHeavyBytes = Math.max(...shards.map((s) => s.heavyBytes))
const ratio = maxHeavyBytes / avgHeavyBytes
assert.ok(
  ratio <= 1.35,
  `heavy shard imbalance too high: max=${maxHeavyBytes} avg=${Math.round(avgHeavyBytes)} ratio=${ratio.toFixed(3)} (> 1.35)`,
)

const findShardOf = (name) => shards.findIndex((s) => s.files.includes(name))
const uiPolishShard = findShardOf('test-uipolish-layout.mjs')
const newAgentShard = findShardOf('test-new-agent-dialog-e2e.mjs')
assert.ok(uiPolishShard >= 0, 'test-uipolish-layout.mjs must be assigned to a shard')
assert.ok(newAgentShard >= 0, 'test-new-agent-dialog-e2e.mjs must be assigned to a shard')
assert.notEqual(
  uiPolishShard,
  newAgentShard,
  `test-uipolish-layout.mjs and test-new-agent-dialog-e2e.mjs must land on different shards (both on ${uiPolishShard})`,
)

// 3. Invalid --shard / --list-shard specs fail clearly with non-zero exit code.
for (const bad of ['4/4', '-1/4', '0/0', 'abc', '', '1/2/3', '1/0', '0/-2']) {
  assert.throws(() => parseShardSpec(bad), `parseShardSpec(${JSON.stringify(bad)}) must throw`)

  const shardRes = spawnSync(process.execPath, [runTestsPath, `--shard=${bad}`], { encoding: 'utf8' })
  assert.notEqual(shardRes.status, 0, `--shard=${bad} must exit non-zero`)
  assert.ok(shardRes.stderr.trim().length > 0, `--shard=${bad} must print error to stderr`)

  const listRes = spawnSync(process.execPath, [runTestsPath, `--list-shard=${bad}`], { encoding: 'utf8' })
  assert.notEqual(listRes.status, 0, `--list-shard=${bad} must exit non-zero`)
  assert.ok(listRes.stderr.trim().length > 0, `--list-shard=${bad} must print error to stderr`)
}

// 4. Exclusive CLI flag combinations must fail fast with exit code 2 (never silently skip tests).
const exclusiveCases = [
  { args: ['--prewarm-dist', '--shard=0/4'], expectStderr: '--prewarm-dist' },
  { args: ['--shard=0/4', '--prewarm-dist'], expectStderr: '--prewarm-dist' },
  { args: ['--prewarm-dist', '--list-shard=0/4'], expectStderr: '--prewarm-dist' },
  { args: ['--prewarm-dist', 'test-foo'], expectStderr: '--prewarm-dist' },
  { args: ['--shard=0/4', '--list-shard=0/4'], expectStderr: '--shard' },
]
for (const { args, expectStderr } of exclusiveCases) {
  const res = spawnSync(process.execPath, [runTestsPath, ...args], { encoding: 'utf8' })
  assert.equal(res.status, 2, `${args.join(' ')} must exit with status 2 (got ${res.status})`)
  assert.ok(
    res.stderr.includes(expectStderr),
    `${args.join(' ')} stderr must mention ${expectStderr} (got: ${res.stderr.trim()})`,
  )
  assert.equal(res.stdout.trim(), '', `${args.join(' ')} must not execute prewarm or list output before failing`)
}

console.log(
  `run-tests sharding: ok (${allFiles.length} files across 4 shards, heavy max/avg=${ratio.toFixed(2)}, heavyBytes=[${shards.map((s) => s.heavyBytes).join(', ')}])`,
)
