import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'

// Scripts that launch Chromium or build/serve the Vite bundle dominate runtime.
export const HEAVY_TEST_RE = /--remote-debugging-port|appDist\s*\(|viteBuild\s*\(|node_modules\/\.bin\/vite/

const cmpLex = (a, b) => (a < b ? -1 : a > b ? 1 : 0)

export function discoverTestFiles(scriptsDir) {
  return readdirSync(scriptsDir)
    .filter((f) => f.startsWith('test-') && f.endsWith('.mjs'))
    .sort(cmpLex)
}

export function parseShardSpec(raw) {
  if (typeof raw !== 'string' || !/^\d+\/\d+$/.test(raw)) {
    throw new Error(`无效的分片参数 "${raw}"，应为 k/N（0 <= k < N，N >= 1）`)
  }
  const [kStr, nStr] = raw.split('/')
  const index = Number(kStr)
  const total = Number(nStr)
  if (!Number.isSafeInteger(index) || !Number.isSafeInteger(total) || total < 1 || index < 0 || index >= total) {
    throw new Error(`无效的分片参数 "${raw}"，应满足 0 <= k < N 且 N >= 1`)
  }
  return { index, total }
}

/**
 * Partition test-*.mjs files into `totalShards` balanced deterministic shards.
 *
 * Heavy scripts (browser/Vite) are sorted by (byteLength DESC, filename ASC)
 * and greedily assigned via LPT (smallest accumulated heavyBytes; ties broken
 * by lowest shard index). Fast scripts are round-robined in lexicographical
 * order. Each shard's final file list is sorted lexicographically.
 */
export function planTestShards(scriptsDir, totalShards, files = discoverTestFiles(scriptsDir)) {
  if (!Number.isSafeInteger(totalShards) || totalShards < 1) {
    throw new Error(`无效的分片总数 "${totalShards}"，应为 >= 1 的整数`)
  }

  const heavy = []
  const fast = []

  for (const name of [...files].sort(cmpLex)) {
    const buf = readFileSync(join(scriptsDir, name))
    const content = buf.toString('utf8')
    if (HEAVY_TEST_RE.test(content)) {
      heavy.push({ name, byteLength: buf.byteLength })
    } else {
      fast.push(name)
    }
  }

  heavy.sort((a, b) => b.byteLength - a.byteLength || cmpLex(a.name, b.name))

  const shards = Array.from({ length: totalShards }, (_, index) => ({
    index,
    heavyBytes: 0,
    heavyFiles: [],
    fastFiles: [],
    files: [],
  }))

  for (const item of heavy) {
    let best = 0
    for (let i = 1; i < totalShards; i++) {
      if (shards[i].heavyBytes < shards[best].heavyBytes) {
        best = i
      }
    }
    shards[best].heavyFiles.push(item.name)
    shards[best].heavyBytes += item.byteLength
  }

  for (let i = 0; i < fast.length; i++) {
    shards[i % totalShards].fastFiles.push(fast[i])
  }

  for (const shard of shards) {
    shard.heavyFiles.sort(cmpLex)
    shard.fastFiles.sort(cmpLex)
    shard.files = [...shard.heavyFiles, ...shard.fastFiles].sort(cmpLex)
  }

  return shards
}
