import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const logicPath = fileURLToPath(new URL('../src/terminal/accessHint.ts', import.meta.url))
const logicSrc = readFileSync(logicPath, 'utf8')
const { outputText } = ts.transpileModule(logicSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  ASK_AUTH_MISSING_KEYS,
  PLAIN_HINT_STORAGE_KEY,
  agentsEmptyMessageKey,
  canCreateAgentInSessions,
  classifyAgentsEmptyState,
  dismissPlainHintHost,
  isPlainHintDismissed,
  readDismissedPlainHosts,
  shouldShowPlainHint,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

function memoryStore(initial = {}) {
  const map = new Map(Object.entries(initial))
  return {
    get: (k) => (map.has(k) ? map.get(k) : null),
    set: (k, v) => map.set(k, v),
  }
}

// 1. Plain terminal top hint banner visibility and per-host dismissal memory.
{
  const store = memoryStore()
  const plainNoMux = { host_id: 7, persistence: 'none', no_mux: true }
  const plainChosen = { host_id: 7, persistence: 'none' }
  const tmuxSess = { host_id: 7, persistence: 'tmux' }
  const otherHostPlain = { host_id: 9, persistence: 'none', no_mux: true }

  assert.equal(shouldShowPlainHint(plainNoMux, {}, store), true)
  assert.equal(shouldShowPlainHint(plainNoMux, { watch: true }, store), false)
  assert.equal(shouldShowPlainHint(plainNoMux, { ended: true }, store), false)
  assert.equal(shouldShowPlainHint(plainChosen, {}, store), false)
  assert.equal(shouldShowPlainHint(tmuxSess, {}, store), false)
  assert.equal(shouldShowPlainHint(null, {}, store), false)

  // Dismiss host 7: hidden for host 7, still shown for host 9.
  dismissPlainHintHost(7, store)
  assert.equal(isPlainHintDismissed(7, store), true)
  assert.equal(isPlainHintDismissed(9, store), false)
  assert.equal(shouldShowPlainHint(plainNoMux, {}, store), false)
  assert.equal(shouldShowPlainHint(otherHostPlain, {}, store), true)

  // Dismissing the same host again does not duplicate entries.
  dismissPlainHintHost(7, store)
  assert.deepEqual(readDismissedPlainHosts(store), [7])

  // Corrupted storage degrades gracefully.
  const bad = memoryStore({ [PLAIN_HINT_STORAGE_KEY]: '{not-json' })
  assert.deepEqual(readDismissedPlainHosts(bad), [])
  assert.equal(shouldShowPlainHint(plainNoMux, {}, bad), true)
}

// 2. Agents page empty-state classification and new-agent eligibility (tmux + herdr).
{
  assert.equal(classifyAgentsEmptyState([]), 'none')
  assert.equal(canCreateAgentInSessions([]), false)
  assert.equal(agentsEmptyMessageKey('none'), 'agents.chatNone')

  assert.equal(classifyAgentsEmptyState([{ persistence: 'none' }]), 'plain_only')
  assert.equal(canCreateAgentInSessions([{ persistence: 'none' }]), false)
  assert.equal(agentsEmptyMessageKey('plain_only'), 'agents.plainOnly')

  assert.equal(classifyAgentsEmptyState([{ persistence: 'tmux' }]), 'mux_empty')
  assert.equal(canCreateAgentInSessions([{ persistence: 'tmux' }]), true)
  assert.equal(agentsEmptyMessageKey('mux_empty'), 'agents.noneInMux')

  assert.equal(classifyAgentsEmptyState([{ persistence: 'herdr' }]), 'mux_empty')
  assert.equal(canCreateAgentInSessions([{ persistence: 'herdr' }]), true)

  assert.equal(classifyAgentsEmptyState([{ persistence: 'none' }, { persistence: 'tmux' }]), 'mux_empty')
  assert.equal(canCreateAgentInSessions([{ persistence: 'none' }, { persistence: 'tmux' }]), true)
}

// 3. Parse i18n.ts zh & en dictionaries and verify copy completeness.
{
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
  const zhStart = i18nSrc.indexOf('const zh = {')
  const enStart = i18nSrc.indexOf('const en: Record<Key, string> = {')
  assert.ok(zhStart >= 0 && enStart > zhStart, 'expected zh and en tables in i18n.ts')
  const zhBlock = i18nSrc.slice(zhStart, enStart)
  const enBlock = i18nSrc.slice(enStart)

  const readEntry = (block, key) => {
    const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    const m = new RegExp(`'${escaped}'\\s*:\\s*(['"])((?:\\\\.|(?!\\1).)*)\\1`).exec(block)
    return m ? m[2] : null
  }

  // Supported agents listed completely in both zh and en empty-state copy.
  const allAgents = ['Claude Code', 'Codex', 'OpenCode', 'Antigravity CLI', 'Devin CLI']
  for (const key of ['agents.plainOnly', 'agents.noneInMux', 'convo.noAgent']) {
    const zhVal = readEntry(zhBlock, key)
    const enVal = readEntry(enBlock, key)
    assert.ok(zhVal, `missing zh key ${key}`)
    assert.ok(enVal, `missing en key ${key}`)
    for (const agent of allAgents) {
      assert.ok(zhVal.includes(agent), `zh ${key} missing ${agent}: ${zhVal}`)
      assert.ok(enVal.includes(agent), `en ${key} missing ${agent}: ${enVal}`)
    }
  }

  // Ask-password missing features list exists in both zh and en and has >= 3 items.
  assert.ok(ASK_AUTH_MISSING_KEYS.length >= 3, 'expected at least 3 ask-password missing items')
  for (const key of ['host.askHint', 'host.askMissingTitle', ...ASK_AUTH_MISSING_KEYS]) {
    assert.ok(readEntry(zhBlock, key), `missing zh key ${key}`)
    assert.ok(readEntry(enBlock, key), `missing en key ${key}`)
  }

  // Dead host persistence keys were removed.
  for (const dead of ['hosts.persistTmux', 'host.persistTmuxHint', 'host.persistHerdrHint', 'host.persistNoneHint']) {
    assert.equal(readEntry(zhBlock, dead), null, `stale zh key ${dead} should be removed`)
    assert.equal(readEntry(enBlock, dead), null, `stale en key ${dead} should be removed`)
  }

  // Plain-terminal hint, switch-to-key, and changelog keys exist in both zh and en.
  for (const key of [
    'agents.reopenMux',
    'agents.sideEmpty',
    'term.plainHint.region',
    'term.plainHint.summary',
    'term.plainHint.impact',
    'term.plainHint.howInstall',
    'term.plainHint.hideInstall',
    'term.plainHint.herdrLabel',
    'term.plainHint.tmuxLabel',
    'term.plainHint.close',
    'host.switchKeyHint',
    'host.switchKeyBtn',
    'host.switchKey.title',
    'host.switchKey.sub',
    'host.switchKey.newKey',
    'host.switchKey.autoGenHint',
    'host.switchKey.go',
    'host.switchKey.going',
    'host.switchKey.doneAdded',
    'host.switchKey.donePresent',
    'host.switchKey.doneNewAdded',
    'host.switchKey.doneNewPresent',
    'corrald.changelogSub',
    'corrald.changelogOlder',
    'corrald.changelogCount',
    'corrald.changelogCountOne',
  ]) {
    assert.ok(readEntry(zhBlock, key), `missing zh key ${key}`)
    assert.ok(readEntry(enBlock, key), `missing en key ${key}`)
  }
}

// 4. Plain-terminal close button has >= 44x44 touch target on phone / coarse pointers.
{
  const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
  assert.match(css, /\.term-plain-hint-close\s*\{\s*width:\s*44px;\s*height:\s*44px;\s*min-width:\s*44px;\s*min-height:\s*44px;\s*\}/)
}

console.log('access-hint: all tests passed')
