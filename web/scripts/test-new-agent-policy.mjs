import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const srcPath = fileURLToPath(new URL('../src/terminal/newAgentPolicy.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  STARTABLE_AGENT_KINDS,
  resolveHostAgentKinds,
  pickDefaultAgentKind,
  readLastKindForHost,
  writeLastKindForHost,
  agentSupportsStartupModel,
  isValidStartupModel,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

// 1. Host agent kind filtering:
// - Unknown / old cached data / empty map / all-unknown -> show all 5 kinds.
for (const agents of [
  undefined,
  null,
  {},
  { claude: 'unknown', codex: 'unknown', opencode: 'unknown', agy: 'unknown', devin: 'unknown' },
]) {
  assert.deepEqual(resolveHostAgentKinds(agents), {
    kinds: [...STARTABLE_AGENT_KINDS],
    known: false,
  })
}

// - Known detection filters strictly to installed kinds in canonical order (pi excluded).
assert.deepEqual(
  resolveHostAgentKinds({
    devin: 'installed',
    codex: 'installed',
    claude: 'missing',
    opencode: 'missing',
    agy: 'missing',
    pi: 'installed',
  }),
  { kinds: ['codex', 'devin'], known: true },
)

// - None installed -> empty kinds with known: true (UI renders explanation instead of empty list).
assert.deepEqual(
  resolveHostAgentKinds({
    claude: 'missing',
    codex: 'missing',
    opencode: 'missing',
    agy: 'missing',
    devin: 'missing',
    pi: 'missing',
  }),
  { kinds: [], known: true },
)

// 2. Default kind selection rules:
// - Uses last kind for host when installed.
assert.equal(pickDefaultAgentKind(['claude', 'codex', 'devin'], 'devin'), 'devin')
assert.equal(pickDefaultAgentKind(['codex', 'opencode'], 'opencode'), 'opencode')

// - Falls back to canonical order (claude -> codex -> opencode -> agy -> devin) when last kind is missing or unset.
assert.equal(pickDefaultAgentKind(['claude', 'codex'], 'devin'), 'claude')
assert.equal(pickDefaultAgentKind(['codex', 'agy', 'devin'], null), 'codex')
assert.equal(pickDefaultAgentKind(['opencode', 'devin'], 'claude'), 'opencode')
assert.equal(pickDefaultAgentKind(['agy', 'devin'], undefined), 'agy')
assert.equal(pickDefaultAgentKind(['devin'], undefined), 'devin')
assert.equal(pickDefaultAgentKind([], 'claude'), null)

// 3. Per-host last-used kind storage (different hosts keep separate defaults).
const mem = new Map()
const store = {
  get: (k) => mem.get(k) ?? null,
  set: (k, v) => mem.set(k, v),
}
assert.equal(readLastKindForHost(store, 1), null)
writeLastKindForHost(store, 1, 'codex')
writeLastKindForHost(store, 2, 'devin')
assert.equal(readLastKindForHost(store, 1), 'codex')
assert.equal(readLastKindForHost(store, 2), 'devin')
assert.equal(readLastKindForHost(store, 3), null)
// Host 1 picks codex; host 2 (if devin uninstalled, only claude+agy) falls back to claude; host 3 defaults to claude.
assert.equal(pickDefaultAgentKind(['claude', 'codex', 'devin'], readLastKindForHost(store, 1)), 'codex')
assert.equal(pickDefaultAgentKind(['claude', 'agy'], readLastKindForHost(store, 2)), 'claude')
assert.equal(pickDefaultAgentKind(['claude', 'codex', 'devin'], readLastKindForHost(store, 3)), 'claude')

// 4. Model field support and validation.
for (const k of STARTABLE_AGENT_KINDS) {
  assert.equal(agentSupportsStartupModel(k), true, `expected ${k} to support startup model`)
}
assert.equal(agentSupportsStartupModel(null), false)
for (const ok of ['', 'opus', 'opus[1m]', 'claude-opus-5-5', 'gpt-5.3-codex', 'opencode-go/deepseek-v4-pro', 'gemini-4-neon-high', 'swe-2-high']) {
  assert.equal(isValidStartupModel(ok), true, `valid model rejected: ${ok}`)
}
for (const bad of ['-m', '--evil', 'opus; rm -rf /', 'gpt$(id)', 'gpt`id`', 'a | b', 'Opus 5.5', 'a\nb']) {
  assert.equal(isValidStartupModel(bad), false, `invalid model accepted: ${bad}`)
}

// 5. Static wiring checks on NewAgentDialog, i18n, and responsive/touch CSS.
const newAgentTsx = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
const i18nTs = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

assert.match(newAgentTsx, /resolveHostAgentKinds/)
assert.match(newAgentTsx, /pickDefaultAgentKind/)
assert.match(newAgentTsx, /writeLastKindForHost/)
assert.match(newAgentTsx, /agent-models\?kind=/)
assert.match(newAgentTsx, /newAgent\.noneInstalled/)
assert.match(newAgentTsx, /newAgent\.modelDefault/)
assert.match(i18nTs, /'newAgent\.noneInstalled':/)
assert.match(i18nTs, /'newAgent\.modelDefault': '默认（由智能体决定）'/)
assert.match(i18nTs, /'newAgent\.modelDefault': 'Default \(agent decides\)'/)
assert.match(termCss, /\.new-agent-kinds button, \.new-agent-more-toggle \{ min-height: 44px; \}/)

console.log('new agent policy tests: ok')
