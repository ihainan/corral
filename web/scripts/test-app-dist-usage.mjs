// Guard: browser suites that load the whole app must get it from appDist()
// (app-dist.mjs). Suites reading web/dist failed, skipped or tested old code
// depending on what the directory held (2026-12-15).
// And a suite that starts Chromium must give it a minute: a cold start on a
// loaded CI runner took more than 15 s (2026-12-15).
import { readdirSync, readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const dir = dirname(fileURLToPath(import.meta.url))
const bad = []
const hasty = []
for (const f of readdirSync(dir)) {
  if (!f.startsWith('test-') || !f.endsWith('.mjs') || f === 'test-app-dist-usage.mjs') continue
  const src = readFileSync(join(dir, f), 'utf8')
  const readsDist = /(?:join|resolve)\(webDir,\s*['"]dist['"]\)/.test(src)
  // A harness page of its own (rollupOptions.input) is a different build; the whole app is not.
  const buildsApp = /viteBuild\(/.test(src) && !/rollupOptions|rolldownOptions|\blib:/.test(src)
  if (readsDist || buildsApp) bad.push(f)
  for (const m of src.matchAll(/chromium (?:cdp|devtools|startup) time[^\n]*\)\), (\d[\d_]*)\)/gi)) {
    if (Number(m[1].replaceAll('_', '')) < 60000) hasty.push(f)
  }
}
if (hasty.length) {
  console.error(`give Chromium at least 60000 ms to start: ${hasty.join(', ')}`)
  process.exit(1)
}
if (bad.length) {
  console.error(`read web/dist or build the whole app themselves; use appDist from ./app-dist.mjs instead: ${bad.join(', ')}`)
  process.exit(1)
}
console.log('app-dist usage: ok')
