import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/bangHint.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { showClaudeBangHint } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

// 1. Claude Code session with draft starting with '!' -> show hint.
for (const draft of ['!', '!ls', '! echo hello-bang && pwd', '!(umask 077; read u; echo ok)', '!\nline2']) {
  assert.equal(showClaudeBangHint({ draft, isClaude: true }), true, `claude draft=${JSON.stringify(draft)}`)
}

// 2. Claude Code session with other drafts -> do not show hint.
for (const draft of ['', '   ', 'echo hi', ' !ls', '\n!ls', 'hello !world', '/compact', '/clear']) {
  assert.equal(showClaudeBangHint({ draft, isClaude: true }), false, `claude non-bang draft=${JSON.stringify(draft)}`)
}

// 3. Non-Claude Code sessions (Codex, Antigravity, OpenCode, Devin) -> never show hint.
for (const draft of ['!', '!ls', '! echo hi', 'hello', '']) {
  assert.equal(showClaudeBangHint({ draft, isClaude: false }), false, `non-claude draft=${JSON.stringify(draft)}`)
}

// 4. Wiring check: AgentsChat renders the hint under .composer-box using
//    showClaudeBangHint({ draft, isClaude: !notClaude }) and convo.bangHint.
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.match(
  chatSrc,
  /showClaudeBangHint\(\{\s*draft,\s*isClaude:\s*!notClaude\s*\}\)\s*&&\s*\(\s*<p className="agents-chat-why is-note is-below">\{t\('convo\.bangHint'\)\}<\/p>\s*\)/,
)

// 5. Both Chinese and English copy exist in i18n.ts.
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const bangMatches = i18nSrc.match(/'convo\.bangHint':/g) ?? []
assert.equal(bangMatches.length, 2, 'convo.bangHint must exist in both zh and en tables')
assert.match(i18nSrc, /'convo\.bangHint':\s*'以 ! 开头会在主机上直接执行这条命令。命令拿不到键盘输入（read、sudo 密码提示等会读到空值），需要输入的命令请到终端里运行。'/)

// 6. CSS rule for .agents-chat-why.is-below exists in terminal.css.
const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
assert.match(cssSrc, /\.term-root \.agents-chat-why\.is-below\s*\{[^}]*margin:\s*6px 0 0;/)

console.log('bangHint: all tests passed')
