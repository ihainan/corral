import { readFileSync } from 'node:fs'
import { spawnSync } from 'node:child_process'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { discoverTestFiles, parseShardSpec, planTestShards } from './testShardPlanner.mjs'

const scriptsDir = dirname(fileURLToPath(import.meta.url))
const nodeMajor = Number(process.versions.node.split('.')[0])

// Scripts requiring a newer Node runtime (e.g. module.registerHooks in Node 22).
const MIN_NODE = {
  'test-ask-draft.mjs': 22,
  'test-ask-screen.mjs': 22,
  'test-panel-countdown.mjs': 22,
  'test-screen-fixtures.mjs': 22,
  'test-screen-fallback.mjs': 22,
}

function parseCliArgs(argv) {
  let prewarmDist = false
  let shardRaw = null
  let listShardRaw = null
  const positional = []

  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]
    if (arg === '--prewarm-dist') {
      prewarmDist = true
    } else if (arg.startsWith('--shard=')) {
      if (shardRaw !== null) throw new Error('重复指定了 --shard 参数')
      shardRaw = arg.slice('--shard='.length)
    } else if (arg === '--shard') {
      if (shardRaw !== null) throw new Error('重复指定了 --shard 参数')
      if (i + 1 >= argv.length) throw new Error('--shard 缺少 k/N 参数')
      shardRaw = argv[++i]
    } else if (arg.startsWith('--list-shard=')) {
      if (listShardRaw !== null) throw new Error('重复指定了 --list-shard 参数')
      listShardRaw = arg.slice('--list-shard='.length)
    } else if (arg === '--list-shard') {
      if (listShardRaw !== null) throw new Error('重复指定了 --list-shard 参数')
      if (i + 1 >= argv.length) throw new Error('--list-shard 缺少 k/N 参数')
      listShardRaw = argv[++i]
    } else if (!arg.startsWith('-')) {
      positional.push(arg)
    } else {
      throw new Error(`未知参数: ${arg}`)
    }
  }

  if (prewarmDist && (shardRaw !== null || listShardRaw !== null || positional.length > 0)) {
    throw new Error('--prewarm-dist cannot be combined with --shard, --list-shard, or test filters')
  }
  if (positional.length > 0) {
    throw new Error(`未知参数: ${positional[0]}`)
  }
  if (shardRaw !== null && listShardRaw !== null) {
    throw new Error('--shard and --list-shard cannot be combined')
  }

  return {
    prewarmDist,
    shard: shardRaw !== null ? parseShardSpec(shardRaw) : null,
    listShard: listShardRaw !== null ? parseShardSpec(listShardRaw) : null,
  }
}

let opts
try {
  opts = parseCliArgs(process.argv.slice(2))
} catch (err) {
  console.error(err instanceof Error ? err.message : String(err))
  process.exit(2)
}

if (opts.prewarmDist) {
  const { appDist } = await import('./app-dist.mjs')
  const dir = await appDist()
  console.log('prewarmed app-dist:', dir)
  process.exit(0)
}

const allFiles = discoverTestFiles(scriptsDir)

if (opts.listShard) {
  const shard = planTestShards(scriptsDir, opts.listShard.total, allFiles)[opts.listShard.index]
  for (const name of shard.files) {
    console.log(name)
  }
  process.exit(0)
}

// TypeScript 7 (the native compiler, used for tsc) ships no JavaScript
// compiler API; the tests transpile with 5.9 under the alias typescript-api.
const directTs = allFiles.filter((f) => /(?:from\s+|import\s*\(\s*)['"]typescript['"]/.test(readFileSync(join(scriptsDir, f), 'utf8')))
if (directTs.length > 0) {
  console.error(`这些测试直接导入了 'typescript'，请改为 'typescript-api'（TypeScript 7 不再提供编译器接口）：${directTs.join('、')}`)
  process.exit(1)
}

const files = opts.shard ? planTestShards(scriptsDir, opts.shard.total, allFiles)[opts.shard.index].files : allFiles

let passed = 0
let skipped = 0
const failed = []

for (const name of files) {
  const need = MIN_NODE[name]
  if (need && nodeMajor < need) {
    console.log(`跳过 ${name}（需要 Node ${need}，当前 Node ${process.versions.node}）`)
    skipped++
    continue
  }
  const full = join(scriptsDir, name)
  const res = spawnSync(process.execPath, [full], { stdio: 'inherit' })
  if (res.error) {
    console.error(`失败: ${name}: ${res.error.message}`)
    failed.push(name)
    continue
  }
  if (res.status !== 0) {
    console.error(`失败: ${name}（退出码 ${res.status ?? res.signal}）`)
    failed.push(name)
    continue
  }
  passed++
}

const label = opts.shard ? `web tests (shard ${opts.shard.index}/${opts.shard.total})` : 'web tests'
console.log(`${label}: ${passed} passed, ${skipped} skipped, ${failed.length} failed`)
// (All are run, so that one push shows every failure.)
if (failed.length > 0) {
  console.error(`失败的测试：${failed.join('、')}`)
  process.exit(1)
}
