import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTS(relPath, replacements = []) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  assert.ok(existsSync(full), `missing module: ${relPath}`)
  let src = readFileSync(full, 'utf8')
  for (const [pattern, rep] of replacements) src = src.replace(pattern, rep)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const sendTextSrc = readFileSync(fileURLToPath(new URL('../src/terminal/sendText.ts', import.meta.url)), 'utf8')
const sendTextJs = ts.transpileModule(sendTextSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const sendTextUrl = `data:text/javascript;base64,${Buffer.from(sendTextJs).toString('base64')}`

const { planComposerSend, composerMultilineContext, muxForegroundSupportsBracketedPaste } = await loadTS(
  '../src/terminal/composerMultiline.ts',
  [[/['"]\.\/sendText['"]/, JSON.stringify(sendTextUrl)]],
)

// 1. Plain (non-persistent) sessions keep bracketedPasteMode-based confirmation.
{
  const pSingle = planComposerSend('ls -la', true, false, { persistence: 'none' })
  assert.equal(pSingle.needsConfirm, false)
  assert.equal(pSingle.lineCount, 1)
  assert.equal(pSingle.payload, 'ls -la\r')

  const pEmpty = planComposerSend('', true, false)
  assert.equal(pEmpty.needsConfirm, false)
  assert.equal(pEmpty.lineCount, 0)
  assert.equal(pEmpty.payload, '\r')

  const pProtected = planComposerSend('echo 1\necho 2', true, true, { persistence: 'none' })
  assert.equal(pProtected.needsConfirm, false)
  assert.equal(pProtected.lineCount, 2)
  assert.equal(pProtected.payload, '\x1b[200~echo 1\recho 2\x1b[201~\r')

  const pSend = planComposerSend('echo 1\necho 2\necho 3', true, false, { persistence: 'none' })
  assert.equal(pSend.needsConfirm, true)
  assert.equal(pSend.lineCount, 3)
  assert.equal(pSend.payload, 'echo 1\recho 2\recho 3\r')

  const pInsert = planComposerSend('echo 1\necho 2', false, false)
  assert.equal(pInsert.needsConfirm, true)
  assert.equal(pInsert.lineCount, 2)
  assert.equal(pInsert.payload, 'echo 1\recho 2')

  for (const sample of ['rm -rf build\n', 'a\r\nb', 'a\rb', 'a\u2028b']) {
    const p = planComposerSend(sample, false, false, { persistence: 'none' })
    assert.equal(p.needsConfirm, true, `plain: expected needsConfirm=true for ${JSON.stringify(sample)}`)
  }
}

// 2. tmux sessions ignore outer bracketedPasteMode (which tmux keeps ON) and decide from gateway foreground info.
{
  // Repro from .brief/tmux-multiline.png: tmux outer bracketedPasteMode=true, pane runs cat.
  const catCtx = composerMultilineContext({
    persistence: 'tmux',
    tmux: { t: 'tmux', focused_cmd: 'cat' },
    tmuxFresh: true,
  })
  const catMulti = planComposerSend('ML-B1\nML-B2', true, true, catCtx)
  assert.equal(catMulti.needsConfirm, true, 'tmux + cat + multiline MUST require confirmation even when bracketedPasteMode=true')
  assert.equal(catMulti.lineCount, 2)
  assert.equal(catMulti.payload, '\x1b[200~ML-B1\rML-B2\x1b[201~\r')

  const catInsert = planComposerSend('ML-B1\nML-B2', false, true, catCtx)
  assert.equal(catInsert.needsConfirm, true, 'tmux + cat + multiline insert MUST require confirmation')

  const catSingle = planComposerSend('ML-B1', true, true, catCtx)
  assert.equal(catSingle.needsConfirm, false, 'tmux + cat + single line must not require confirmation')

  // Interactive shells that support bracketed paste: bash, zsh, fish (including login shell "-" and paths).
  for (const shell of ['bash', '-bash', '/bin/bash', 'zsh', '-zsh', '/usr/bin/zsh', 'fish', '-fish', '/opt/homebrew/bin/fish']) {
    const ctx = composerMultilineContext({
      persistence: 'tmux',
      tmux: { t: 'tmux', focused_cmd: shell },
      tmuxFresh: true,
    })
    assert.equal(planComposerSend('a\nb', true, true, ctx).needsConfirm, false, `tmux shell ${shell} multiline should not confirm`)
    assert.equal(planComposerSend('a', true, true, ctx).needsConfirm, false, `tmux shell ${shell} single line should not confirm`)
  }

  // Bash version handling: < 5.1 (4.x / 5.0) requires confirmation when known; >= 5.1 or unknown does not.
  for (const ver of ['3.2.57', '4', '4.4', '4.4.20', '5.0', '5.0.17']) {
    const p = planComposerSend('a\nb', true, true, {
      persistence: 'tmux',
      metaFresh: true,
      focusedCmd: 'bash',
      bashVersion: ver,
    })
    assert.equal(p.needsConfirm, true, `tmux bash ${ver} should require confirmation`)
  }
  for (const ver of ['5.1', '5.1.16', '5.2.21(1)-release', undefined, '']) {
    const p = planComposerSend('a\nb', true, true, {
      persistence: 'tmux',
      metaFresh: true,
      focusedCmd: 'bash',
      bashVersion: ver,
    })
    assert.equal(p.needsConfirm, false, `tmux bash ${String(ver)} should not require confirmation`)
  }
  for (const cmd of ['bash4', 'bash-4.4', 'bash-5.0']) {
    const p = planComposerSend('a\nb', true, true, { persistence: 'tmux', metaFresh: true, focusedCmd: cmd })
    assert.equal(p.needsConfirm, true, `tmux ${cmd} should require confirmation`)
  }
  for (const cmd of ['bash5', 'bash-5.1', 'bash-5.2']) {
    const p = planComposerSend('a\nb', true, true, { persistence: 'tmux', metaFresh: true, focusedCmd: cmd })
    assert.equal(p.needsConfirm, false, `tmux ${cmd} should not require confirmation`)
  }

  // Known agent CLIs in tmux: direct binary names, runtime-hosted (node/bun), and Claude native versioned comm.
  for (const cmd of ['claude', 'claude-code', 'codex', 'opencode', 'agy', 'antigravity', 'devin', 'pi']) {
    const ctx = composerMultilineContext({
      persistence: 'tmux',
      tmux: { t: 'tmux', focused_cmd: cmd },
      tmuxFresh: true,
    })
    assert.equal(planComposerSend('a\nb', true, true, ctx).needsConfirm, false, `tmux agent cmd ${cmd} should not confirm`)
  }
  for (const [agent, cmd] of [
    ['claude', '2.1.76'],
    ['claude', 'node'],
    ['codex', 'node'],
    ['opencode', 'bun'],
    ['agy', 'node'],
    ['devin', 'node'],
    ['pi', 'node'],
  ]) {
    const ctx = composerMultilineContext({
      persistence: 'tmux',
      tmux: { t: 'tmux', focused_agent: agent, focused_cmd: cmd },
      tmuxFresh: true,
    })
    assert.equal(planComposerSend('a\nb', true, true, ctx).needsConfirm, false, `tmux agent ${agent} via ${cmd} should not confirm`)
  }

  // Bare runtimes / version strings without a known agent must still confirm.
  for (const cmd of ['node', 'bun', 'deno', '2.1.76']) {
    const ctx = composerMultilineContext({
      persistence: 'tmux',
      tmux: { t: 'tmux', focused_cmd: cmd },
      tmuxFresh: true,
    })
    assert.equal(planComposerSend('a\nb', true, true, ctx).needsConfirm, true, `tmux bare ${cmd} without agent must confirm`)
  }

  // Non-allowlisted foreground programs MUST confirm in tmux (even if a background/stopped agent matched the pane).
  for (const cmd of ['cat', 'python', 'python3', 'sh', '-sh', '/bin/sh', 'dash', 'ash', 'ssh', 'vim', 'less', 'pip', 'ping', 'unknown', '']) {
    const ctx = composerMultilineContext({
      persistence: 'tmux',
      tmux: { t: 'tmux', focused_cmd: cmd },
      tmuxFresh: true,
    })
    assert.equal(planComposerSend('a\nb', true, true, ctx).needsConfirm, true, `tmux cmd ${JSON.stringify(cmd)} multiline must confirm`)
    assert.equal(planComposerSend('a', true, true, ctx).needsConfirm, false, `tmux cmd ${JSON.stringify(cmd)} single line must not confirm`)
  }
  {
    const suspendedAgentCtx = composerMultilineContext({
      persistence: 'tmux',
      tmux: { t: 'tmux', focused_agent: 'claude', focused_cmd: 'cat' },
      tmuxFresh: true,
    })
    assert.equal(
      planComposerSend('a\nb', true, true, suspendedAgentCtx).needsConfirm,
      true,
      'tmux foreground cat must override stopped/matched focused_agent=claude',
    )
  }

  // Missing, stale, or lost tmux metadata MUST fail closed for multiline and allow single-line.
  for (const opts of [
    { persistence: 'tmux', tmux: null, tmuxFresh: false },
    { persistence: 'tmux', tmux: { t: 'tmux', focused_cmd: 'bash' }, tmuxFresh: false },
    { persistence: 'tmux', tmux: { t: 'tmux', focused_cmd: 'bash', lost: true }, tmuxFresh: true },
  ]) {
    const ctx = composerMultilineContext(opts)
    assert.equal(planComposerSend('a\nb', true, true, ctx).needsConfirm, true, `tmux stale/lost metadata must confirm: ${JSON.stringify(opts)}`)
    assert.equal(planComposerSend('a', true, true, ctx).needsConfirm, false, `tmux stale/lost single line must not confirm: ${JSON.stringify(opts)}`)
  }
}

// 3. herdr sessions ignore outer bracketedPasteMode and decide from herdr metadata.
{
  // Known agent CLIs reported by herdr focused_agent do not require confirmation.
  for (const agent of ['claude', 'Claude Code', 'codex', 'opencode', 'OpenCode', 'agy', 'antigravity', 'devin', 'pi']) {
    const ctx = composerMultilineContext({
      persistence: 'herdr',
      herdr: { t: 'herdr', focused_agent: agent },
      herdrFresh: true,
    })
    assert.equal(planComposerSend('line 1\nline 2', true, true, ctx).needsConfirm, false, `herdr agent ${agent} multiline should not confirm`)
    assert.equal(planComposerSend('line 1', true, true, ctx).needsConfirm, false, `herdr agent ${agent} single line should not confirm`)
  }

  // If herdr metadata carries focused_cmd, interactive shells pass while cat/python/sh/dash/ssh confirm.
  for (const cmd of ['bash', 'zsh', 'fish']) {
    const ctx = composerMultilineContext({
      persistence: 'herdr',
      herdr: { t: 'herdr', focused_cmd: cmd },
      herdrFresh: true,
    })
    assert.equal(planComposerSend('line 1\nline 2', true, true, ctx).needsConfirm, false, `herdr shell ${cmd} should not confirm`)
  }
  for (const cmd of ['cat', 'python', 'python3', 'sh', 'dash', 'ssh']) {
    const ctx = composerMultilineContext({
      persistence: 'herdr',
      herdr: { t: 'herdr', focused_cmd: cmd },
      herdrFresh: true,
    })
    assert.equal(planComposerSend('line 1\nline 2', true, true, ctx).needsConfirm, true, `herdr cmd ${cmd} must confirm`)
    assert.equal(planComposerSend('line 1', true, true, ctx).needsConfirm, false, `herdr cmd ${cmd} single line must not confirm`)
  }

  // Non-agent herdr pane (no focused_agent and no focused_cmd), unknown agent, stale, lost, or missing metadata MUST confirm multiline.
  for (const opts of [
    { persistence: 'herdr', herdr: { t: 'herdr' }, herdrFresh: true },
    { persistence: 'herdr', herdr: { t: 'herdr', focused_agent: '' }, herdrFresh: true },
    { persistence: 'herdr', herdr: { t: 'herdr', focused_agent: 'unknown' }, herdrFresh: true },
    { persistence: 'herdr', herdr: { t: 'herdr', focused_agent: 'ping' }, herdrFresh: true },
    { persistence: 'herdr', herdr: { t: 'herdr', focused_agent: 'claude' }, herdrFresh: false },
    { persistence: 'herdr', herdr: { t: 'herdr', focused_agent: 'claude', lost: true }, herdrFresh: true },
    { persistence: 'herdr', herdr: null, herdrFresh: false },
  ]) {
    const ctx = composerMultilineContext(opts)
    assert.equal(planComposerSend('line 1\nline 2', true, true, ctx).needsConfirm, true, `herdr fail-closed case must confirm: ${JSON.stringify(opts)}`)
    assert.equal(planComposerSend('line 1\nline 2', false, true, ctx).needsConfirm, true, `herdr fail-closed insert must confirm: ${JSON.stringify(opts)}`)
    assert.equal(planComposerSend('line 1', true, true, ctx).needsConfirm, false, `herdr single line must not confirm: ${JSON.stringify(opts)}`)
  }

  // Helper sanity check.
  assert.equal(muxForegroundSupportsBracketedPaste(undefined), false)
}

// 4. Terminal.tsx wires composerMultilineContext + planComposerSend into sendComposer with a <Confirm> dialog and bilingual copy.
const termSrc = readFileSync(fileURLToPath(new URL('../src/pages/Terminal.tsx', import.meta.url)), 'utf8')
assert.match(termSrc, /composerMultilineContext\(/, 'Terminal.tsx must derive multiline context via composerMultilineContext')
assert.match(termSrc, /planComposerSend\(/, 'Terminal.tsx must use planComposerSend in sendComposer')
assert.match(termSrc, /term\.multilineConfirmTitle/, 'Terminal.tsx must render multiline confirmation title')
assert.match(termSrc, /term\.multilineConfirmBody/, 'Terminal.tsx must render multiline confirmation body')
assert.match(termSrc, /term\.multilineConfirmSend/, 'Terminal.tsx must render multiline confirmation action')

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
for (const key of [
  'term.multilineConfirmTitle',
  'term.multilineConfirmBody',
  'term.multilineConfirmInsertBody',
  'term.multilineConfirmSend',
  'term.multilineConfirmInsert',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) || []
  assert.equal(matches.length, 2, `i18n key ${key} must exist in both zh-CN and en (found ${matches.length})`)
}

console.log('test-composer-multiline: ok')
