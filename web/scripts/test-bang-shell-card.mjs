import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}, jsx = false) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  const preamble = jsx ? `const React = globalThis.__TEST_REACT__\n` : ''
  return `data:text/javascript;base64,${Buffer.from(preamble + outputText).toString('base64')}`
}

globalThis.__TEST_REACT__ = React
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)

const activeStepUrl = loadTs('../src/terminal/activeStep.ts')
const rewindFilesUrl = loadTs('../src/terminal/rewindFiles.ts')
const shellCardUrl = loadTs('../src/terminal/shellCard.ts')
const shellCard = await import(shellCardUrl)

const convoItemsUrl = loadTs('../src/terminal/convoItems.ts', {
  '../i18n': i18nUrl,
  './activeStep': activeStepUrl,
  './rewindFiles': rewindFilesUrl,
  './shellCard': shellCardUrl,
})
const convoItems = await import(convoItemsUrl)

const workGroupUrl = loadTs('../src/terminal/workGroup.ts', {
  './activeStep': activeStepUrl,
})
const convoSearchUrl = loadTs('../src/terminal/convoSearch.ts', {
  './convoItems': convoItemsUrl,
  './shellCard': shellCardUrl,
  './workGroup': workGroupUrl,
})
const convoSearch = await import(convoSearchUrl)

const lucideStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export function SquareTerminal(props) { return React.createElement('svg', { 'data-icon': 'SquareTerminal', width: props.size, height: props.size }) }
export function Copy(props) { return React.createElement('svg', { 'data-icon': 'Copy', width: props.size, height: props.size }) }
export function Wrench(props) { return React.createElement('svg', { 'data-icon': 'Wrench', width: props.size, height: props.size }) }
`,
).toString('base64')}`

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const useState = React.useState
export default React
`,
).toString('base64')}`

const cardCompUrl = loadTs(
  '../src/terminal/ShellCommandCard.tsx',
  {
    react: reactStubUrl,
    'lucide-react': lucideStubUrl,
    '../i18n': i18nUrl,
    './shellCard': shellCardUrl,
  },
  true,
)
const { ShellCommandCard } = await import(cardCompUrl)

const labelsZh = {
  omitted: '… 中间省略了一部分 …',
  omittedLines: (n) => `… 中间省略 ${n} 行 …`,
  cut: '内容太长，只显示了开头',
}

const entry = (seq, role, parts, extra = {}) => ({
  seq,
  rev: seq,
  id: 'e' + seq,
  role,
  ts: '2026-12-07T01:30:00.000Z',
  parts,
  ...extra,
})

// 1. Agent gating: only Claude Code gets the shell command card.
{
  assert.equal(shellCard.isClaudeAgent('claude'), true)
  assert.equal(shellCard.isClaudeAgent('Claude'), true)
  assert.equal(shellCard.isClaudeAgent(undefined, 'Claude Code'), true)
  assert.equal(shellCard.isClaudeAgent(undefined, 'claude'), true)

  for (const other of ['codex', 'opencode', 'agy', 'devin', 'pi']) {
    assert.equal(shellCard.isClaudeAgent(other), false, `bindAgent=${other}`)
    assert.equal(shellCard.isClaudeAgent(undefined, other), false, `program=${other}`)
  }
  assert.equal(shellCard.isClaudeAgent(undefined, undefined), false)
}

// 2. Parsing logged & pending "!" commands.
{
  assert.equal(
    shellCard.parseLoggedBangCommand(entry(1, 'user', [{ kind: 'text', text: '! git status' }])),
    'git status',
  )
  assert.equal(
    shellCard.parseLoggedBangCommand(entry(2, 'user', [{ kind: 'text', text: '! echo a\necho b' }])),
    'echo a\necho b',
  )
  assert.equal(
    shellCard.parseLoggedBangCommand(entry(3, 'user', [{ kind: 'text', text: 'normal prompt' }])),
    null,
  )
  assert.equal(
    shellCard.parseLoggedBangCommand(entry(4, 'user', [{ kind: 'text', text: '! ' }])),
    null,
  )
  assert.equal(
    shellCard.parseLoggedBangCommand(
      entry(5, 'user', [
        { kind: 'image', path: '/tmp/a.png' },
        { kind: 'text', text: '! look at image' },
      ]),
    ),
    null,
  )

  assert.equal(shellCard.parsePendingBangCommand('!ls -la'), 'ls -la')
  assert.equal(shellCard.parsePendingBangCommand('! ls -la'), 'ls -la')
  assert.equal(shellCard.parsePendingBangCommand('!\necho hi'), 'echo hi')
  assert.equal(shellCard.parsePendingBangCommand('!'), null)
  assert.equal(shellCard.parsePendingBangCommand('!   '), null)
  assert.equal(shellCard.parsePendingBangCommand('/compact'), null)
  assert.equal(shellCard.parsePendingBangCommand('hello !world'), null)
}

// 3. Pairing in convoItems: pairs shell output into command card & hides standalone shell note.
{
  const entries = [
    entry(1, 'user', [{ kind: 'text', text: '! git status' }]),
    entry(2, 'note', [{ kind: 'shell', shell: { out: 'On branch main' } }]),
    entry(3, 'user', [{ kind: 'text', text: 'hello' }]),
    entry(4, 'assistant', [{ kind: 'text', text: 'hi' }]),
  ]

  // Claude Code: paired, shell note not emitted separately.
  const claudeList = convoItems.items(entries, false, false, { claudeBang: true })
  assert.equal(claudeList.length, 3)
  assert.equal(claudeList[0].kind, 'user')
  assert.deepEqual(claudeList[0].bang, {
    cmd: 'git status',
    shell: { out: 'On branch main' },
    running: false,
  })
  assert.equal(claudeList[1].kind, 'user')
  assert.equal(claudeList[1].bang, undefined)
  assert.equal(claudeList[2].kind, 'answer')

  // Other agents (e.g. Pi / Codex): unchanged, NOT paired.
  const otherList = convoItems.items(entries, false, false, { claudeBang: false })
  assert.equal(otherList.length, 4)
  assert.equal(otherList[0].kind, 'user')
  assert.equal(otherList[0].bang, undefined)
  assert.equal(otherList[1].kind, 'note')
  assert.equal(otherList[1].e.parts[0].shell.out, 'On branch main')
}

// 4. Pairing boundary: does not cross another user message, preserves intermediate non-shell note,
//    and preserves extra non-shell parts on a mixed note entry.
{
  const entries = [
    entry(1, 'user', [{ kind: 'text', text: '! true' }]),
    // No shell note for "! true" — next entry is another user message.
    entry(2, 'user', [{ kind: 'text', text: '! ls' }]),
    entry(3, 'note', [{ kind: 'text', text: 'background note' }]),
    entry(4, 'note', [
      { kind: 'shell', shell: { out: 'README.md' } },
      { kind: 'text', text: 'extra note' },
    ]),
  ]
  const list = convoItems.items(entries, false, false, { claudeBang: true })
  assert.equal(list[0].kind, 'user')
  assert.equal(list[0].bang.cmd, 'true')
  assert.equal(list[0].bang.shell, undefined)
  assert.equal(list[0].bang.running, false)

  assert.equal(list[1].kind, 'user')
  assert.equal(list[1].bang.cmd, 'ls')
  assert.equal(list[1].bang.shell.out, 'README.md')
  assert.equal(list[1].bang.running, false)

  // Intermediate note & extra non-shell part kept; no standalone shell part remains.
  const notes = list.filter((it) => it.kind === 'note')
  assert.equal(notes.length, 2)
  assert.equal(notes[0].e.parts[0].text, 'background note')
  assert.equal(notes[1].e.parts.length, 1)
  assert.equal(notes[1].e.parts[0].text, 'extra note')
}

// 5. Running state: before output arrives while working -> running=true and no synthetic "work" row;
//    once output arrives (or working=false) -> running=false.
{
  const pendingOut = [entry(1, 'user', [{ kind: 'text', text: '! sleep 5' }])]
  const runningList = convoItems.items(pendingOut, true, true, { claudeBang: true })
  assert.equal(runningList.length, 1, 'must not append synthetic empty work item under running bang card')
  assert.equal(runningList[0].bang.running, true)
  assert.equal(runningList[0].bang.shell, undefined)

  const idleList = convoItems.items(pendingOut, false, false, { claudeBang: true })
  assert.equal(idleList.length, 1)
  assert.equal(idleList[0].bang.running, false)

  const arrivedNoOut = [
    entry(1, 'user', [{ kind: 'text', text: '! sleep 5' }]),
    entry(2, 'note', [{ kind: 'shell', shell: { out: '(Bash completed with no output)' } }]),
  ]
  const doneList = convoItems.items(arrivedNoOut, true, true, { claudeBang: true })
  assert.equal(doneList[0].bang.running, false)
  assert.equal(doneList[0].bang.shell.out, '(Bash completed with no output)')
}

// 6. Collapse to last 12 lines, expand back, no-output sentinel, stderr, truncation info.
{
  // No output: undefined
  const vNone = shellCard.buildShellOutputView(undefined, false, labelsZh)
  assert.equal(vNone.isEmpty, true)
  assert.equal(vNone.copyText, '')

  // No output: Claude Code sentinel
  const vSentinel = shellCard.buildShellOutputView(
    { out: '(Bash completed with no output)' },
    false,
    labelsZh,
  )
  assert.equal(vSentinel.isEmpty, true)
  assert.equal(vSentinel.copyText, '')

  // Sentinel stdout + real stderr -> stderr shown, sentinel hidden
  const vErrOnly = shellCard.buildShellOutputView(
    { out: '(Bash completed with no output)', err: 'boom: fail' },
    false,
    labelsZh,
  )
  assert.equal(vErrOnly.isEmpty, false)
  assert.equal(vErrOnly.showStdout, false)
  assert.equal(vErrOnly.showStderr, true)
  assert.equal(vErrOnly.stderrText, 'boom: fail')
  assert.equal(vErrOnly.copyText, 'boom: fail')

  // Exactly 12 lines -> not collapsible
  const twelve = Array.from({ length: 12 }, (_, i) => `line ${i + 1}`).join('\n')
  const v12 = shellCard.buildShellOutputView({ out: twelve }, false, labelsZh)
  assert.equal(v12.canCollapse, false)
  assert.equal(v12.totalLines, 12)
  assert.equal(v12.stdoutHead, twelve)

  // 20 lines -> collapsed shows last 12 lines (9..20), expanded shows all 20; copyText always has all 20
  const twenty = Array.from({ length: 20 }, (_, i) => `line ${i + 1}`).join('\n')
  const v20Collapsed = shellCard.buildShellOutputView({ out: twenty }, false, labelsZh)
  assert.equal(v20Collapsed.canCollapse, true)
  assert.equal(v20Collapsed.totalLines, 20)
  assert.equal(
    v20Collapsed.stdoutHead,
    Array.from({ length: 12 }, (_, i) => `line ${i + 9}`).join('\n'),
  )
  assert.equal(v20Collapsed.copyText, twenty)

  const v20Expanded = shellCard.buildShellOutputView({ out: twenty }, true, labelsZh)
  assert.equal(v20Expanded.stdoutHead, twenty)

  // Server-truncated output with out_tail + omitted
  const tail15 = Array.from({ length: 15 }, (_, i) => `tail ${i + 1}`).join('\n')
  const shTrunc = { out: 'head 1\nhead 2', out_tail: tail15, omitted: 42, truncated: true }
  const vTruncCollapsed = shellCard.buildShellOutputView(shTrunc, false, labelsZh)
  assert.equal(vTruncCollapsed.canCollapse, true)
  assert.equal(vTruncCollapsed.totalLines, 2 + 15 + 42)
  assert.equal(vTruncCollapsed.stdoutHead, '')
  assert.equal(vTruncCollapsed.stdoutGap, '… 中间省略 42 行 …')
  assert.equal(
    vTruncCollapsed.stdoutTail,
    Array.from({ length: 12 }, (_, i) => `tail ${i + 4}`).join('\n'),
  )
  const vTruncExpanded = shellCard.buildShellOutputView(shTrunc, true, labelsZh)
  assert.equal(vTruncExpanded.stdoutHead, 'head 1\nhead 2')
  assert.equal(vTruncExpanded.stdoutGap, '… 中间省略 42 行 …')
  assert.equal(vTruncExpanded.stdoutTail, tail15)

  // Combined stdout (10 lines) + stderr (5 lines) = 15 lines -> collapsed keeps all 5 stderr + last 7 stdout
  const out10 = Array.from({ length: 10 }, (_, i) => `out ${i + 1}`).join('\n')
  const err5 = Array.from({ length: 5 }, (_, i) => `err ${i + 1}`).join('\n')
  const vMixCollapsed = shellCard.buildShellOutputView({ out: out10, err: err5, err_cut: true }, false, labelsZh)
  assert.equal(vMixCollapsed.canCollapse, true)
  assert.equal(vMixCollapsed.totalLines, 15)
  assert.equal(vMixCollapsed.stdoutHead, Array.from({ length: 7 }, (_, i) => `out ${i + 4}`).join('\n'))
  assert.equal(vMixCollapsed.stderrText, err5)
  assert.equal(vMixCollapsed.stderrCut, labelsZh.cut)
}

// 7. Search integration: finds both command and paired output, skips no-output sentinel.
{
  const paired = convoItems.items(
    [
      entry(1, 'user', [{ kind: 'text', text: '! pytest -q' }]),
      entry(2, 'note', [{ kind: 'shell', shell: { out: '3 passed', err: 'DeprecationWarning' } }]),
      entry(3, 'user', [{ kind: 'text', text: '! true' }]),
      entry(4, 'note', [{ kind: 'shell', shell: { out: '(Bash completed with no output)' } }]),
    ],
    false,
    false,
    { claudeBang: true },
  )
  const f0 = convoSearch.fieldsOf(paired[0])
  assert.ok(f0.some(([field, text]) => field === 'user' && text.includes('pytest')))
  assert.ok(f0.some(([field, text]) => field === 'output' && text.includes('3 passed')))
  assert.ok(f0.some(([field, text]) => field === 'output' && text.includes('DeprecationWarning')))

  const f1 = convoSearch.fieldsOf(paired[1])
  assert.ok(!f1.some(([, text]) => text.includes('Bash completed with no output')))
}

// 8. Playwright-free SSR render checks (zh-CN and en).
{
  const twenty = Array.from({ length: 20 }, (_, i) => `out-line-${i + 1}`).join('\n')

  // 8a. zh-CN: header, "$ " prefix without "!", stdout + stderr label, copy buttons, collapse button.
  i18n.setLang('zh-CN')
  const htmlZh = renderToStaticMarkup(
    React.createElement(ShellCommandCard, {
      cmd: 'git status --short',
      shell: { out: twenty, err: 'warning: LF will be replaced' },
      time: '09:42',
      onCopy: () => {},
      meta: React.createElement('div', { className: 'convo-meta' }, 'menu'),
    }),
  )
  assert.ok(htmlZh.includes('data-icon="SquareTerminal"'), 'header terminal icon')
  assert.ok(htmlZh.includes('width="14"'), '14px icon')
  assert.ok(htmlZh.includes('终端命令'), 'zh header label')
  assert.ok(htmlZh.includes('09:42'), 'timestamp in header')
  assert.ok(htmlZh.includes('$ '), '$ prefix')
  assert.ok(htmlZh.includes('>git status --short<'), 'command without leading !')
  assert.ok(!htmlZh.includes('! git status'), 'leading ! must be stripped')
  assert.ok(htmlZh.includes('错误输出'), 'zh stderr label')
  assert.ok(htmlZh.includes('convo-shell-card-pre is-err'), 'stderr danger class')
  assert.ok(htmlZh.includes('展开全部 21 行'), 'zh expand button with total lines')
  assert.ok(!htmlZh.includes('out-line-1<') && !htmlZh.includes('out-line-1\n'), 'collapsed hides early lines')
  assert.ok(htmlZh.includes('out-line-20'), 'collapsed shows tail lines')
  assert.ok(htmlZh.includes('aria-label="复制命令"'), 'copy command button')
  assert.ok(htmlZh.includes('aria-label="复制输出"'), 'copy output button')

  // Expanded view shows line 1 and collapse button
  const htmlZhExp = renderToStaticMarkup(
    React.createElement(ShellCommandCard, {
      cmd: 'git status --short',
      shell: { out: twenty },
      initialExpanded: true,
      onCopy: () => {},
    }),
  )
  assert.ok(htmlZhExp.includes('out-line-1\n'), 'expanded shows first line')
  assert.ok(htmlZhExp.includes('收起'), 'zh collapse button')

  // No output (sentinel) -> muted "没有输出", no literal sentinel, no copy-output button
  const htmlZhNoOut = renderToStaticMarkup(
    React.createElement(ShellCommandCard, {
      cmd: 'true',
      shell: { out: '(Bash completed with no output)' },
      onCopy: () => {},
    }),
  )
  assert.ok(htmlZhNoOut.includes('没有输出'), 'zh no-output label')
  assert.ok(!htmlZhNoOut.includes('Bash completed with no output'), 'must hide literal sentinel')
  assert.ok(htmlZhNoOut.includes('aria-label="复制命令"'), 'still has copy command button')
  assert.ok(!htmlZhNoOut.includes('aria-label="复制输出"'), 'hides copy output when no output')

  // Running / pending -> muted "运行中…"
  const htmlZhRun = renderToStaticMarkup(
    React.createElement(ShellCommandCard, {
      cmd: 'sleep 3',
      running: true,
      pending: true,
      sending: true,
      onCopy: () => {},
    }),
  )
  assert.ok(htmlZhRun.includes('convo-user is-shell-card convo-pending is-sending'), 'pending classes')
  assert.ok(htmlZhRun.includes('运行中…'), 'zh running label')

  // Truncated with omitted lines preserves existing omission wording
  const htmlZhOmit = renderToStaticMarkup(
    React.createElement(ShellCommandCard, {
      cmd: 'cat big.log',
      shell: { out: 'h1', out_tail: twenty, omitted: 88, truncated: true },
      onCopy: () => {},
    }),
  )
  assert.ok(htmlZhOmit.includes('… 中间省略 88 行 …'), 'preserves zh omission wording')

  // 8b. English copy
  i18n.setLang('en')
  const htmlEn = renderToStaticMarkup(
    React.createElement(ShellCommandCard, {
      cmd: 'ls -la',
      shell: { out: twenty, err: 'denied' },
      time: '09:42',
      onCopy: () => {},
    }),
  )
  assert.ok(htmlEn.includes('Shell command'), 'en header label')
  assert.ok(htmlEn.includes('stderr'), 'en stderr label')
  assert.ok(htmlEn.includes('Show all 21 lines'), 'en expand label')
  assert.ok(htmlEn.includes('aria-label="Copy command"'), 'en copy cmd')
  assert.ok(htmlEn.includes('aria-label="Copy output"'), 'en copy out')

  const htmlEnNoOut = renderToStaticMarkup(
    React.createElement(ShellCommandCard, { cmd: 'true', onCopy: () => {} }),
  )
  assert.ok(htmlEnNoOut.includes('No output'), 'en no-output label')

  const htmlEnRun = renderToStaticMarkup(
    React.createElement(ShellCommandCard, { cmd: 'make', running: true, onCopy: () => {} }),
  )
  assert.ok(htmlEnRun.includes('Running…'), 'en running label')
}

// 9. CSS tokens, light/dark contrast, and responsive rules check.
{
  const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
  assert.match(css, /\.convo-shell-card\s*\{[^}]*border:\s*1px solid var\(--term-line\)/)
  assert.match(css, /\.convo-shell-card\s*\{[^}]*border-radius:\s*var\(--r-md,\s*var\(--r\)\)/)
  assert.match(css, /\.convo-shell-card\s*\{[^}]*background:\s*var\(--term-chrome\)/)
  assert.match(css, /\.convo-shell-card-out\s*\{[^}]*border-top:\s*1px solid var\(--term-line\)/)
  assert.match(css, /\.convo-shell-card-cmd-body\s*\{[^}]*overflow-wrap:\s*anywhere/)
  assert.match(css, /\.convo-shell-card-pre\s*\{[^}]*overflow-wrap:\s*anywhere/)
  assert.match(css, /\.convo-shell-card-pre\.is-err\s*\{\s*color:\s*var\(--term-danger-text\)/)
  assert.match(css, /@media \(max-width: 640px\)\s*\{\s*\.convo-user\.is-shell-card\s*\{[^}]*width:\s*100%[^}]*max-width:\s*100%/)

  const schemesUrl = loadTs('../src/terminal/schemes.ts')
  const themesUrl = loadTs('../src/terminal/themes.ts', { './schemes': schemesUrl })
  const { contrast } = await import(themesUrl)
  const tokenBlock = (sel) => {
    const start = css.indexOf(sel)
    assert.ok(start >= 0, `missing ${sel}`)
    const block = css.slice(start, css.indexOf('}', start))
    const get = (name) => {
      const m = new RegExp(`${name}:\\s*(#[0-9a-fA-F]{6})`).exec(block)
      assert.ok(m, `missing ${name} in ${sel}`)
      return m[1]
    }
    return {
      chrome: get('--term-chrome'),
      fg: get('--term-fg'),
      fg3: get('--term-fg-3'),
      danger: get('--term-danger-text'),
    }
  }
  for (const sel of ['.term-root.dark, .term-vars.dark', '.term-root.light, .term-vars.light']) {
    const tok = tokenBlock(sel)
    assert.ok(contrast(tok.fg, tok.chrome) >= 4.5, `${sel} fg on chrome`)
    assert.ok(contrast(tok.fg3, tok.chrome) >= 4.5, `${sel} fg-3 on chrome`)
    assert.ok(contrast(tok.danger, tok.chrome) >= 4.5, `${sel} danger on chrome`)
  }
}

// 10. P1 #5: maskFailureSecrets & buildFailureFixDraft secret masking (JSON keys, JWTs, URL query params, cmd line).
{
  const fakeJwt = 'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyMTIzIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c'
  const jsonErr = `{"access_token": "${fakeJwt}", "apiKey": "secret123", "client_secret": "xyz987", "empty": "", "ok": true}`
  const maskedJson = shellCard.maskFailureSecrets(jsonErr)
  assert.ok(!maskedJson.includes('eyJhbGci'), 'masks JWT inside JSON access_token')
  assert.ok(!maskedJson.includes('secret123'), 'masks camelCase JSON apiKey')
  assert.ok(!maskedJson.includes('xyz987'), 'masks JSON client_secret')
  assert.ok(maskedJson.includes('"access_token": "***"'), 'preserves JSON key and quotes for access_token')
  assert.ok(maskedJson.includes('"apiKey": "***"'), 'preserves JSON key and quotes for apiKey')
  assert.ok(maskedJson.includes('"client_secret": "***"'), 'preserves JSON key and quotes for client_secret')
  assert.ok(maskedJson.includes('"empty": ""') && maskedJson.includes('"ok": true'), 'keeps non-secret JSON fields intact')

  const rawJwtMasked = shellCard.maskFailureSecrets(`Auth failed for token ${fakeJwt} on request`)
  assert.ok(!rawJwtMasked.includes('eyJhbGci'), 'masks standalone raw JWT')
  assert.ok(rawJwtMasked.includes('eyJ***'), 'replaces raw JWT with eyJ***')

  const urlMasked = shellCard.maskFailureSecrets('GET https://api.example.com/v1/data?access_token=tok_live_9999&page=2&api_key=k_abc123')
  assert.ok(!urlMasked.includes('tok_live_9999'), 'masks URL query access_token')
  assert.ok(!urlMasked.includes('k_abc123'), 'masks URL query api_key')
  assert.ok(urlMasked.includes('access_token=***'), 'replaces query token value with ***')
  assert.ok(urlMasked.includes('page=2'), 'preserves non-secret query params')

  const draft = shellCard.buildFailureFixDraft({
    cmd: `curl "https://api.example.com/sync?access_token=cmd_tok_777" -d '{"apiKey":"cmd_secret_888"}'`,
    exitCode: 22,
    stderr: `HTTP 401: {"client_secret": "resp_sec_999", "jwt": "${fakeJwt}"}`,
  })
  assert.ok(!draft.includes('cmd_tok_777'), 'masks URL token in opts.cmd')
  assert.ok(!draft.includes('cmd_secret_888'), 'masks JSON secret in opts.cmd')
  assert.ok(!draft.includes('resp_sec_999'), 'masks JSON client_secret in stderr')
  assert.ok(!draft.includes('eyJhbGci'), 'masks JWT in stderr')
  assert.ok(draft.includes('退出码 22'), 'includes exit code in draft')

  // POSIX PWD / OLDPWD must NOT be masked, while password / PASSWD ARE masked
  const envLine = 'PWD=/workspace/corral OLDPWD=/home/user PASSWD=supersecret {"password": "db_pass_42"}'
  const maskedEnv = shellCard.maskFailureSecrets(envLine)
  assert.ok(maskedEnv.includes('PWD=/workspace/corral'), 'preserves POSIX PWD path intact')
  assert.ok(maskedEnv.includes('OLDPWD=/home/user'), 'preserves POSIX OLDPWD path intact')
  assert.ok(!maskedEnv.includes('supersecret') && maskedEnv.includes('PASSWD=***'), 'masks PASSWD env var')
  assert.ok(!maskedEnv.includes('db_pass_42') && maskedEnv.includes('"password": "***"'), 'masks JSON password')

  // R2 P1 #2: space-separated CLI secret flags, curl -u basic auth, escaped JSON quotes, and escaped quotes inside JSON values
  const cliFlagMasked = shellCard.maskFailureSecrets('cli deploy --token my-secret-val --api-key "quoted key 123" --region us-east-1')
  assert.ok(!cliFlagMasked.includes('my-secret-val') && cliFlagMasked.includes('--token ***'), 'masks space-separated --token flag')
  assert.ok(!cliFlagMasked.includes('quoted key 123') && cliFlagMasked.includes('--api-key "***"'), 'masks quoted --api-key flag')
  assert.ok(cliFlagMasked.includes('--region us-east-1'), 'keeps non-secret CLI flags intact')

  const curlBasicMasked = shellCard.maskFailureSecrets('curl -u admin:s3cr3tPass https://api.example.com/v1')
  assert.ok(!curlBasicMasked.includes('s3cr3tPass') && curlBasicMasked.includes('-u admin:***'), 'masks curl -u basic auth password')

  const curlQuotedDq = shellCard.maskFailureSecrets('curl -u "admin:s3cr3t" https://api.example.com/v1')
  assert.ok(!curlQuotedDq.includes('s3cr3t') && curlQuotedDq.includes('-u "admin:***"'), 'masks double-quoted curl -u basic auth')

  const curlQuotedSq = shellCard.maskFailureSecrets("curl -u 'admin:s3cr3t' https://api.example.com/v1")
  assert.ok(!curlQuotedSq.includes('s3cr3t') && curlQuotedSq.includes("-u 'admin:***'"), 'masks single-quoted curl -u basic auth')

  const curlUserEq = shellCard.maskFailureSecrets('curl --user="admin:s3cr3t" https://api.example.com/v1')
  assert.ok(!curlUserEq.includes('s3cr3t') && curlUserEq.includes('--user="admin:***"'), 'masks curl --user="user:pass"')

  const curlUserEsc = shellCard.maskFailureSecrets('curl -u \\"admin:s3cr3t\\" https://api.example.com/v1')
  assert.ok(!curlUserEsc.includes('s3cr3t') && curlUserEsc.includes('-u \\"admin:***\\"'), 'masks escaped-quoted curl -u basic auth')

  const curlUserNoPass = shellCard.maskFailureSecrets('curl -u admin https://api.example.com/v1')
  assert.equal(curlUserNoPass, 'curl -u admin https://api.example.com/v1', 'leaves curl -u without password untouched')

  const escapedJsonCmd = shellCard.maskFailureSecrets('curl -d "{\\"access_token\\":\\"tok_live_12345\\"}" https://api.example.com')
  assert.ok(!escapedJsonCmd.includes('tok_live_12345'), 'masks backslash-escaped JSON access_token in shell command')
  assert.ok(escapedJsonCmd.includes('\\"access_token\\":\\"***\\"'), 'preserves escaped JSON quote wrapper')

  const escapedInnerQuote = shellCard.maskFailureSecrets('{"password": "p@ss\\"word123", "user": "alice"}')
  assert.ok(!escapedInnerQuote.includes('p@ss') && !escapedInnerQuote.includes('word123'), 'masks JSON secret containing escaped quote completely')
  assert.ok(escapedInnerQuote.includes('"password": "***"') && escapedInnerQuote.includes('"user": "alice"'), 'preserves surrounding JSON structure')
}

console.log('bangShellCard: all tests passed')
