import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const idPath = fileURLToPath(new URL('../src/terminal/sessionIdentity.ts', import.meta.url))
const idSrc = readFileSync(idPath, 'utf8')
const { outputText: idJs } = ts.transpileModule(idSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { resolveCardSessionIdentity, UNKNOWN_SESSION_ID } = await import(
  `data:text/javascript;base64,${Buffer.from(idJs).toString('base64')}`
)

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const cardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/sessionCard.tsx', import.meta.url)), 'utf8')
const appCss = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')

// 1. Claude Code with valid session ID and message name
assert.deepEqual(
  resolveCardSessionIdentity({
    sessionId: '11111111-2222-4333-8444-555555555501',
    agent: 'claude',
    sessionName: '接口方案评审',
  }),
  {
    sessionId: '11111111-2222-4333-8444-555555555501',
    sessionName: '接口方案评审',
  },
)

// 2. Claude Code with empty/missing name -> omitted
assert.deepEqual(
  resolveCardSessionIdentity({
    sessionId: '11111111-2222-4333-8444-555555555501',
    agent: 'claude',
    sessionName: '   ',
  }),
  {
    sessionId: '11111111-2222-4333-8444-555555555501',
    sessionName: undefined,
  },
)

// 3. Antigravity exposes custom sessionName; other non-Claude agents do not
assert.deepEqual(
  resolveCardSessionIdentity({
    sessionId: '11111111-2222-4333-8444-555555555502',
    agent: 'agy',
    sessionName: 'Antigravity 调试会话',
  }),
  {
    sessionId: '11111111-2222-4333-8444-555555555502',
    sessionName: 'Antigravity 调试会话',
  },
)
for (const agent of ['codex', 'opencode', 'devin', 'pi', undefined]) {
  assert.deepEqual(
    resolveCardSessionIdentity({
      sessionId: '11111111-2222-4333-8444-555555555502',
      agent,
      sessionName: 'should-not-show',
    }),
    {
      sessionId: '11111111-2222-4333-8444-555555555502',
      sessionName: undefined,
    },
    `agent ${String(agent)} must not display session name`,
  )
}

// 4. Placeholder all-zero session ID is filtered out
assert.deepEqual(
  resolveCardSessionIdentity({
    sessionId: UNKNOWN_SESSION_ID,
    agent: 'claude',
    sessionName: '',
  }),
  {
    sessionId: undefined,
    sessionName: undefined,
  },
)

// 5. Bilingual i18n keys exist
for (const key of [
  'card.session',
  'card.sessionId',
  'card.sessionName',
  'card.sessionNameHint',
  'card.copySessionId',
  'card.copySessionName',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
  assert.equal(matches?.length, 2, `i18n key ${key} must exist in both zh-CN and en`)
}

// 6. SessionCard renders copyable rows and CSS guards narrow viewports
assert.match(cardSrc, /card\.sessionName/, 'SessionCard must render message name label')
assert.match(cardSrc, /copyIdentity\('name'/, 'SessionCard must support copying message name')
assert.match(appCss, /\.scard-id-label\s*\{[^}]*flex:\s*none;[^}]*white-space:\s*nowrap;/, 'label must not wrap into vertical text')
assert.match(appCss, /\.scard-id-val\s*\{[^}]*min-width:\s*0;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/, 'long session id/name must truncate cleanly on narrow screens')

console.log('session identity & Claude message name: all tests passed')
