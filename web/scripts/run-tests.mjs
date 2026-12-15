import { readdirSync, readFileSync } from 'node:fs'
import { spawnSync } from 'node:child_process'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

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

const files = readdirSync(scriptsDir)
  .filter((f) => f.startsWith('test-') && f.endsWith('.mjs'))
  .sort()

// TypeScript 7 (the native compiler, used for tsc) ships no JavaScript
// compiler API; the tests transpile with 5.9 under the alias typescript-api.
const directTs = files.filter((f) => /(?:from\s+|import\s*\(\s*)['"]typescript['"]/.test(readFileSync(join(scriptsDir, f), 'utf8')))
if (directTs.length > 0) {
  console.error(`这些测试直接导入了 'typescript'，请改为 'typescript-api'（TypeScript 7 不再提供编译器接口）：${directTs.join('、')}`)
  process.exit(1)
}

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

console.log(`web tests: ${passed} passed, ${skipped} skipped, ${failed.length} failed`)
// (All are run, so that one push shows every failure.)
if (failed.length > 0) {
  console.error(`失败的测试：${failed.join('、')}`)
  process.exit(1)
}
