// The pane in front named only after the first reading (the sessions poll
// brings a tmux session's focused pane): the conversation read is carried
// over, not reset, so the dock's question card is not redrawn from nothing.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/convoCarry.ts', import.meta.url))
const { outputText } = ts.transpileModule(readFileSync(srcPath, 'utf8'), {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { shouldCarryConvo, nextViewIdentity, adoptsTab } = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

// Unknown -> the pane the reading is bound to: the same agent, carried.
assert.equal(shouldCarryConvo(undefined, '%0', '%0'), true)
// Unknown -> another pane: another agent, read afresh.
assert.equal(shouldCarryConvo(undefined, '%3', '%0'), false)
// Nothing bound yet (no agent read): nothing to carry.
assert.equal(shouldCarryConvo(undefined, '%0', undefined), false)
// One known pane to another: never carried.
assert.equal(shouldCarryConvo('%0', '%1', '%1'), false)
// To no pane: never carried.
assert.equal(shouldCarryConvo('%0', undefined, '%0'), false)
assert.equal(shouldCarryConvo(undefined, undefined, '%0'), false)

// The agent view's identity (AgentChat's key in AgentsChat.tsx).
{
  // A tmux session listed by itself, then as the agent in its pane %0: the same view.
  const a = nextViewIdentity(undefined, 'S', undefined, '2|tmux|name:w')
  assert.equal(a.view, '2|tmux|name:w')
  const b = nextViewIdentity(a, 'S', '%0', '2|tmux|sock#1|$0|%0')
  assert.equal(b.view, a.view, 'paneless -> paned in the same session keeps the view')
  // And keeps it after, while the entry stays the same.
  const c = nextViewIdentity(b, 'S', '%0', '2|tmux|sock#1|$0|%0')
  assert.equal(c.view, a.view)
  assert.equal(nextViewIdentity(c, 'S', '%0', '2|tmux|sock#1|$0|%0'), c, 'unchanged: the same object')
  // Another pane of it: another agent, another view.
  assert.equal(nextViewIdentity(c, 'S', '%1', '2|tmux|sock#1|$0|%1').view, '2|tmux|sock#1|$0|%1')
  // Another session: another view, even paneless -> paned.
  assert.equal(nextViewIdentity(a, 'T', '%0', '3|tmux|x|%0').view, '3|tmux|x|%0')
  // Paned -> paneless is not carried either.
  assert.equal(nextViewIdentity(c, 'S', undefined, '2|tmux|name:w').view, '2|tmux|name:w')
}
// The tab in front: the session's, adopted by its agent in place.
{
  const tab = { s: 'S', key: '2|tmux|name:w' }
  const cur = { s: 'S', pane: '%0', key: '2|tmux|sock#1|$0|%0' }
  assert.equal(adoptsTab(tab, cur, false), true, 'the session tab becomes its agent tab')
  assert.equal(adoptsTab(tab, cur, true), false, 'the agent has a tab already: gone to, not adopted')
  assert.equal(adoptsTab({ ...tab, s: 'T' }, cur, false), false, 'another session')
  assert.equal(adoptsTab({ ...tab, pane: '%1' }, cur, false), false, 'a tab of a pane already')
  assert.equal(adoptsTab(tab, { ...cur, pane: undefined }, false), false, 'nothing to adopt')
  assert.equal(adoptsTab({ ...cur }, cur, false), false, 'the same key: nothing to do')
  assert.equal(adoptsTab(undefined, cur, false), false)
}
const chat = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.match(chat, /<AgentChat\s+key=\{ident\.view \+ ' ' \+ gEntry\.s\.id\}/, 'AgentChat must be keyed by the view identity, not the raw entry key')

// The hook does it before it begins the new pane's reading: what was read is
// put under the new key first, so begin() finds it rather than resetting.
const convo = readFileSync(fileURLToPath(new URL('../src/terminal/conversation.ts', import.meta.url)), 'utf8')
const effect = convo.slice(convo.indexOf('const paneSeen = useRef'), convo.indexOf('const loadOlder = useCallback'))
assert.ok(effect.length > 0, 'pane effect not found in conversation.ts')
const carry = effect.indexOf('shouldCarryConvo(')
const set = effect.indexOf('kept.set(to, k)')
const poke = effect.indexOf('poke.current()')
assert.ok(carry > 0 && set > carry && poke > set, 'the pane effect must carry the reading to the new key before poke.current()')
assert.match(effect, /!kept\.has\(to\)/, 'a reading already kept for the new pane must not be overwritten')

assert.match(chat, /adoptsTab\(\{ s: f\.s, pane: f\.pane, key: f\.key \}/, 'the tab-sync effect must adopt the session tab before opening another')
console.log('test-convo-carry: ok')
