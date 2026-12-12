import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function toDataUrl(tsSource) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const screenDecorUrl = toDataUrl(readFileSync(fileURLToPath(new URL('../src/terminal/screenDecor.ts', import.meta.url)), 'utf8'))
const wrapWidthUrl = toDataUrl(readFileSync(fileURLToPath(new URL('../src/terminal/wrapWidth.ts', import.meta.url)), 'utf8'))
const askScreenUrl = toDataUrl(
  readFileSync(fileURLToPath(new URL('../src/terminal/askScreen.ts', import.meta.url)), 'utf8')
    .replace("'./screenDecor'", JSON.stringify(screenDecorUrl))
    .replace("'./wrapWidth'", JSON.stringify(wrapWidthUrl)),
)
const menuUrl = toDataUrl(
  readFileSync(fileURLToPath(new URL('../src/terminal/menu.ts', import.meta.url)), 'utf8').replace(
    "'./screenDecor'",
    JSON.stringify(screenDecorUrl),
  ),
)
const askGuardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/askGuard.ts', import.meta.url)), 'utf8')
  .replace("'./askScreen'", JSON.stringify(askScreenUrl))
  .replace("'./menu'", JSON.stringify(menuUrl))

const {
  ASK_SUBMIT_COOLDOWN_MS,
  isAskCooldownActive,
  remainingAskCooldownMs,
  classifyNotWaitingScreen,
  resolveAskAnswerKey,
} = await import(toDataUrl(askGuardSrc))

// 1. Post-submit click cooldown (~1s) prevents accidental double-clicks onto another option (002).
assert.equal(ASK_SUBMIT_COOLDOWN_MS, 1000)
assert.equal(isAskCooldownActive(0, 5000), false)
assert.equal(isAskCooldownActive(5000, 5000), true)
assert.equal(isAskCooldownActive(5000, 5400), true)
assert.equal(isAskCooldownActive(5000, 5999), true)
assert.equal(isAskCooldownActive(5000, 6000), false)
assert.equal(isAskCooldownActive(5000, 4999), false)
assert.equal(remainingAskCooldownMs(5000, 5250), 750)
assert.equal(remainingAskCooldownMs(5000, 6500), 0)

// 2. Classifying freshly re-read terminal screens after `not_waiting` (002).
assert.equal(classifyNotWaitingScreen(null, 'claude'), 'dismiss')
assert.equal(classifyNotWaitingScreen({ text: '   \n\n  ' }, 'claude'), 'dismiss')
assert.equal(classifyNotWaitingScreen({ text: 'alice@host:~/acme-api$ ' }, 'claude'), 'dismiss')
assert.equal(
  classifyNotWaitingScreen(
    {
      text: [
        'Bash command',
        '────────────────────',
        '  go test ./...',
        '────────────────────',
        'Do you want to proceed?',
        '❯ 1. Yes',
        "  2. Yes, and don't ask again for go test commands in ~/acme-api",
        '  3. No',
      ].join('\n'),
    },
    'claude',
  ),
  'in_terminal',
)
assert.equal(
  classifyNotWaitingScreen(
    {
      text: [
        'Would you like to run the following command?',
        '  rm -rf build',
        '› 1. Yes, proceed (y)',
        '  2. No, and tell Codex what to do differently (esc)',
      ].join('\n'),
    },
    'codex',
  ),
  'in_terminal',
)

// 3. Esc only leaves card focus and never triggers a destructive refusal (017).
assert.deepEqual(resolveAskAnswerKey('Escape', ['1', '2', '3']), { action: 'blur' })
assert.deepEqual(resolveAskAnswerKey('Escape', []), { action: 'blur' })
assert.deepEqual(resolveAskAnswerKey('1', ['1', '2', '3']), { action: 'choose', key: '1' })
assert.deepEqual(resolveAskAnswerKey('3', ['1', '2', '3']), { action: 'choose', key: '3' })
assert.deepEqual(resolveAskAnswerKey('4', ['1', '2', '3']), { action: 'ignore' })
assert.deepEqual(resolveAskAnswerKey('Enter', ['1', '2', '3']), { action: 'ignore' })

// 4. Layout & wiring verification in ReplyDialog.tsx (002 & 017).
const replySrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
// Error banner sits at the top of .convo-ask (above question/options) in both views.
const structuredStart = replySrc.indexOf('if (structured && screen && (asking || state.kind === \'review\'))')
const structuredErr = replySrc.indexOf('{errorBanner}', structuredStart)
const structuredPanel = replySrc.indexOf('<AskPanel', structuredStart)
assert.ok(structuredStart > 0 && structuredErr > structuredStart && structuredErr < structuredPanel, 'structured card must place errorBanner above AskPanel')

const defaultStart = replySrc.indexOf('<div className={\'convo-ask\' + (fresh ? \' is-new\' : \'\')} role="group" aria-label={waiting} ref={cardRef}')
const defaultErr = replySrc.indexOf('{errorBanner}', defaultStart)
const defaultQ = replySrc.indexOf('<div className="convo-ask-q">', defaultStart)
const defaultEnd = replySrc.lastIndexOf('</div>')
assert.ok(defaultStart > 0 && defaultErr > defaultStart && defaultErr < defaultQ, 'default ask card must place errorBanner above question and options')
assert.equal(replySrc.slice(defaultQ, defaultEnd).includes('{errorBanner}'), false, 'ask card must not render error below options')
assert.equal(replySrc.slice(defaultQ, defaultEnd).includes('className="err"'), false, 'ask card must not render bottom error paragraph')
// useAnswerKeys does not pass 'esc' as an answer key.
assert.equal(replySrc.includes("[...opts.map((o) => o.key), 'esc']"), false, 'useAnswerKeys must not bind Esc to refuse')

// 5. Copy verification in i18n.ts (002 & 017).
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
assert.match(i18nSrc, /'reply\.notWaiting': '它已经不在等这个回答了，没有发送任何按键。'/)
assert.match(i18nSrc, /'reply\.notDeliveredInTerminal': '选择没有送到终端，请在终端里直接选择。'/)
assert.equal(i18nSrc.match(/'reply\.notDeliveredInTerminal':/g)?.length, 2, 'reply.notDeliveredInTerminal must exist in zh and en')
assert.match(i18nSrc, /'convo\.askKeys': '按 1–\{n\} 选择，Esc 退出卡片焦点'/)
assert.match(i18nSrc, /'convo\.askKeysCodex': '按 1–\{n\} 选择，Esc 退出卡片焦点'/)
assert.match(i18nSrc, /'convo\.askKeysArm': '点一下卡片后可按 1–\{n\} 选择，Esc 退出焦点'/)
assert.match(i18nSrc, /'convo\.askKeysArmCodex': '点一下卡片后可按 1–\{n\} 选择，Esc 退出焦点'/)
assert.match(i18nSrc, /'convo\.askKeys': '1–\{n\} to choose, Esc to leave card'/)
assert.match(i18nSrc, /'convo\.askKeysCodex': '1–\{n\} to choose, Esc to leave card'/)
assert.match(i18nSrc, /'convo\.askKeysArm': 'Click the card to use 1–\{n\}, Esc to leave'/)
assert.match(i18nSrc, /'convo\.askKeysArmCodex': 'Click the card to use 1–\{n\}, Esc to leave'/)

console.log('ask guard tests: all passed')
