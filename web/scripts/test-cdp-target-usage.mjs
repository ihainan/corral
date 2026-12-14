// Guard: browser suites must attach through waitPageTarget (cdp-target.mjs).
// Reading /json/list once races Chromium's first tab on a busy machine; the
// pattern came back in a suite added after the helper existed (2026-12-14).
import { readdirSync, readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const dir = dirname(fileURLToPath(import.meta.url))
const bad = []
for (const f of readdirSync(dir)) {
  if (!f.endsWith('.mjs') || f === 'cdp-target.mjs' || f === 'test-cdp-target-usage.mjs') continue
  const src = readFileSync(join(dir, f), 'utf8')
  if (src.includes('/json/list')) bad.push(f)
}
if (bad.length) {
  console.error(`read /json/list directly; use waitPageTarget from ./cdp-target.mjs instead: ${bad.join(', ')}`)
  process.exit(1)
}
console.log('cdp-target usage: ok')
