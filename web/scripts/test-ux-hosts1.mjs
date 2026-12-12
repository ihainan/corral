import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

if (typeof globalThis.navigator === 'undefined') {
  globalThis.navigator = { language: 'zh-CN' }
}

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

function transpileToDataURL(rel, transforms = []) {
  let src = readSrc(rel)
  for (const [from, to] of transforms) src = src.replace(from, to)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const screenDecorUrl = transpileToDataURL('../src/terminal/screenDecor.ts')
const wrapWidthUrl = transpileToDataURL('../src/terminal/wrapWidth.ts')
const askScreenUrl = transpileToDataURL('../src/terminal/askScreen.ts', [
  ["'./screenDecor'", `'${screenDecorUrl}'`],
  ["'./wrapWidth'", `'${wrapWidthUrl}'`],
])
const menuUrl = transpileToDataURL('../src/terminal/menu.ts', [["'./screenDecor'", `'${screenDecorUrl}'`]])
const tmuxRowUrl = transpileToDataURL('../src/terminal/tmuxRow.ts', [
  ["import type { HerdrAgent, SessionInfo } from '../api'", ''],
  ["import { readAskScreen } from './askScreen'", `import { readAskScreen } from '${askScreenUrl}'`],
  // (Only the module path: the imported names grow, and an exact line silently stopped matching.)
  ["from './menu'", `from '${menuUrl}'`],
])
const hostsLogic = await import(
  transpileToDataURL('../src/pages/hostsLogic.ts', [
    ["import { usefulSessionTitle } from '../terminal/tmuxRow'", `import { usefulSessionTitle } from '${tmuxRowUrl}'`],
  ]),
)
const corraldLogic = await import(transpileToDataURL('../src/corraldLogic.ts'))
const accessHint = await import(transpileToDataURL('../src/terminal/accessHint.ts'))
const herdrLogic = await import(transpileToDataURL('../src/terminal/herdrInstallLogic.ts'))
const i18nUrl = transpileToDataURL('../src/i18n.ts')
const i18nMod = await import(i18nUrl)
const pageText = await import(
  transpileToDataURL('../src/pages/pageText.ts', [
    ["from '../i18n'", `from '${i18nUrl}'`],
  ]),
)

const i18nSrc = readSrc('../src/i18n.ts')
const corraldDlgSrc = readSrc('../src/components/CorraldDialogs.tsx')
const hostsSrc = readSrc('../src/pages/Hosts.tsx')
const hostEditSrc = readSrc('../src/pages/HostEdit.tsx')
const connectSrc = readSrc('../src/connect.tsx')
const badgeSrc = readSrc('../src/components/AccessTierBadge.tsx')
const keysSrc = readSrc('../src/pages/Keys.tsx')
const authSrc = readSrc('../src/pages/Auth.tsx')
const appSrc = readSrc('../src/app.tsx')
const settingsSrc = readSrc('../src/pages/Settings.tsx')
const appCss = readSrc('../src/styles/app.css')

// 005: Delete host confirmation uses danger Dialog, reports active sessions/forwards & keeps SSH keys, toasts on delete.
{
  const mixed = hostsLogic.summarizeHostDeleteImpact(
    [{ persistence: 'none' }, { persistence: 'tmux' }, { persistence: 'herdr' }],
    2,
  )
  assert.deepEqual(mixed, { sessionCount: 3, plainCount: 1, muxCount: 2, forwardCount: 2 })

  const plainOnly = hostsLogic.summarizeHostDeleteImpact([{ persistence: 'none' }, {}], 0)
  assert.deepEqual(plainOnly, { sessionCount: 2, plainCount: 2, muxCount: 0, forwardCount: 0 })

  const idle = hostsLogic.summarizeHostDeleteImpact([], -1)
  assert.deepEqual(idle, { sessionCount: 0, plainCount: 0, muxCount: 0, forwardCount: 0 })

  assert.match(corraldDlgSrc, /<Dialog[\s\S]*tone="danger"[\s\S]*className="delete-host-dialog"/)
  assert.match(corraldDlgSrc, /className="btn btn-danger"/)
  assert.match(corraldDlgSrc, /toast\(t\('hosts\.deleted', \{ name: host\.name \}\)\)/)
  assert.match(corraldDlgSrc, /t\('hosts\.deleteKeepKeys'\)/)
  assert.match(hostsSrc, /forwardingEnabled=\{boot\.forwarding\}/)
  assert.match(hostsSrc, /sessions=\{running\.filter\(\(x\) => x\.host_id === h\.id\)\}/)
}

// 059: Delete host reports VS Code stop/remove failures instead of silently closing.
{
  const okBoth = corraldLogic.classifyDeleteHostCleanup(
    { deleted: true, reachable: true, corrald: { state: 'removed' }, vscode: { stopped: true, removed: true } },
    { remove_corrald: true, stop_vscode: true, remove_vscode: true },
  )
  assert.equal(okBoth.hasFailure, false)
  assert.equal(okBoth.corrald.outcome, 'removed')
  assert.equal(okBoth.vscode.status, 'removed')

  const vscodeUnreachable = corraldLogic.classifyDeleteHostCleanup(
    { deleted: true, reachable: false, vscode: { error: 'unreachable' } },
    { remove_corrald: false, stop_vscode: true, remove_vscode: true },
  )
  assert.equal(vscodeUnreachable.hasFailure, true)
  assert.equal(vscodeUnreachable.vscode.status, 'failed')
  assert.equal(vscodeUnreachable.vscode.action, 'remove')
  assert.equal(vscodeUnreachable.vscode.unreachable, true)
  assert.equal(vscodeUnreachable.vscode.cmd, corraldLogic.VSCODE_REMOVE_CMD)

  const vscodeStopFail = corraldLogic.classifyDeleteHostCleanup(
    { deleted: true, reachable: true, vscode: { error: 'kill_failed' } },
    { remove_corrald: false, stop_vscode: true, remove_vscode: false },
  )
  assert.equal(vscodeStopFail.hasFailure, true)
  assert.equal(vscodeStopFail.vscode.status, 'failed')
  assert.equal(vscodeStopFail.vscode.action, 'stop')
  assert.equal(vscodeStopFail.vscode.reason, 'kill_failed')
  assert.equal(vscodeStopFail.vscode.cmd, corraldLogic.VSCODE_STOP_CMD)

  const notRequested = corraldLogic.classifyDeleteHostCleanup(
    { deleted: true, reachable: false },
    { remove_corrald: false, stop_vscode: false, remove_vscode: false },
  )
  assert.equal(notRequested.hasFailure, false)
  assert.equal(notRequested.vscode.status, 'none')
}

// 018 & 043: Standard badge no longer says "tmux"; basic badge uses neutral styling; ask-auth popup has single merged item.
{
  i18nMod.setLang('zh-CN')
  assert.equal(i18nMod.t('access.badge.standard'), '标准')
  assert.equal(i18nMod.t('access.badge.basic'), '基础')
  assert.equal(i18nMod.t('access.tier.label'), '可用功能')
  assert.equal(i18nMod.t('access.detail.standardTitle'), '可用功能：标准')

  i18nMod.setLang('en')
  assert.equal(i18nMod.t('access.badge.standard'), 'Standard')
  assert.equal(i18nMod.t('access.badge.basic'), 'Basic')
  assert.equal(i18nMod.t('access.tier.label'), 'Available features')
  assert.equal(i18nMod.t('access.detail.standardTitle'), 'Features: Standard')

  assert.equal(accessHint.tierBadgeKey('standard'), 'access.badge.standard')
  assert.equal(accessHint.tierBadgeKey('basic'), 'access.badge.basic')
  assert.equal(accessHint.tierBadgeKey('full'), null)
  assert.equal(accessHint.tierBadgeKey(''), null)

  // 043: basic badge uses neutral surface instead of warning color
  const basicCss = /\.access-tier-badge\.is-basic\s*\{([^}]*)\}/.exec(appCss)?.[1] ?? ''
  assert.ok(basicCss && !basicCss.includes('--warn'), '.access-tier-badge.is-basic must use neutral styling')

  // 043: ask-auth host with unknown caps produces a single merged item
  const askItems = accessHint.tierMissingItems({ level: 'basic', auth: 'ask', tmux: 'unknown', herdr: 'unknown' })
  assert.equal(askItems.length, 1)
  assert.equal(askItems[0].id, 'ask')
  assert.equal(askItems[0].action, 'switch_to_key')
}

// 023: "Open…" menu item + persistence-respecting "New <type> session"
{
  const base = { id: 1, name: 'box', address: '10.0.0.1', port: 22, username: 'alice', auth: 'key', credential_id: 1, jump_host_id: null, tmux_session: '', herdr_session: '', created_at: 1, updated_at: 1, last_connected_at: 1, version: 1 }
  // persistence=tmux wins even when herdr is also installed
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, persistence: 'tmux', capabilities: { tmux: 'installed', herdr: 'installed' } }),
    { kind: 'tmux_new' },
  )
  // persistence=herdr chooses herdr_new when installed
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, persistence: 'herdr', capabilities: { tmux: 'installed', herdr: 'installed' } }),
    { kind: 'herdr_new' },
  )
  // persistence=tmux falls back to herdr_new when tmux is explicitly missing
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, persistence: 'tmux', capabilities: { tmux: 'missing', herdr: 'installed' } }),
    { kind: 'herdr_new' },
  )
  // persistence=none always creates plain shell
  assert.deepEqual(
    hostsLogic.newSessionChoiceForHost({ ...base, persistence: 'none', capabilities: { tmux: 'installed', herdr: 'installed' } }),
    { kind: 'shell' },
  )
  assert.equal(hostsLogic.newSessionLabelKey({ kind: 'herdr_new' }), 'hosts.newHerdrSession')
  assert.equal(hostsLogic.newSessionLabelKey({ kind: 'tmux_new' }), 'hosts.newTmuxSession')
  assert.equal(hostsLogic.newSessionLabelKey({ kind: 'shell' }), 'hosts.newPlainSession')
  assert.match(hostsSrc, /label: t\('hosts\.openMenu'\)/)
}

// 024: New host defaults to key auth and uses unified public-key installation wording
{
  assert.match(hostEditSrc, /useState<Auth>\('key'\)/)
  assert.match(hostEditSrc, /t\('host\.installKeyNew'\)/)
  i18nMod.setLang('zh-CN')
  assert.equal(i18nMod.t('host.switchKeyBtn'), '用密码装上公钥并改用密钥')
  i18nMod.setLang('en')
  assert.equal(i18nMod.t('host.switchKeyBtn'), 'Install public key with password')
}

// 025 + B38: Agent CLIs wording mentions PATH; Pi-only note explains terminal launch; running agents suppress orange warning dot
{
  i18nMod.setLang('zh-CN')
  assert.equal(i18nMod.t('hostCaps.agents'), '智能体命令行')
  assert.match(i18nMod.t('hostCaps.agentsNone'), /PATH/)
  assert.doesNotMatch(i18nMod.t('newAgent.noneInstalled'), /Pi/)
  assert.match(i18nMod.t('newAgent.piOnlyInstalled'), /Pi/)
  i18nMod.setLang('en')
  assert.equal(i18nMod.t('hostCaps.agents'), 'Agent CLIs')
  assert.match(i18nMod.t('hostCaps.agentsNone'), /PATH/)
  assert.doesNotMatch(i18nMod.t('newAgent.noneInstalled'), /Pi/)
  assert.match(i18nMod.t('newAgent.piOnlyInstalled'), /Pi/)
  assert.match(badgeSrc, /installed\.length > 0 \? 'ok' : hasRunningAgents \? 'info' : 'missing'/)
}

// 048: Field errors clear on edit and on address auto-split
{
  const initial = { address: 'bad addr', username: 'bad user', port: 'bad port', name: 'too long' }
  const afterSplit = pageText.clearFieldErrors(initial, ['address', 'username', 'port', ''])
  assert.deepEqual(afterSplit, { name: 'too long' })
  // No-op preserves object identity
  assert.equal(pageText.clearFieldErrors(afterSplit, ['address']), afterSplit)
  assert.match(hostEditSrc, /clearErr\('address', 'username', 'port'\)/)
}

// 049: Ask-password auth failure does not duplicate toast, avoids jargon, and links to host settings
{
  assert.ok(
    !/if \(e\.code === 'auth_failed' && h\.auth === 'ask'\) \{\s*toast\(/.test(connectSrc),
    'ask-auth failure must not emit duplicate toast',
  )
  assert.match(connectSrc, /connect\.passwordFailed/)
  assert.match(connectSrc, /navigate\(`\/hosts\/\$\{props\.host\.id\}\/edit`\)/)
  i18nMod.setLang('zh-CN')
  assert.ok(!i18nMod.t('error.auth_failed').includes('凭据'))
  assert.match(i18nMod.t('connect.passwordFailed', { user: 'alice' }), /alice/)
}

// 057: Never offer herdr install when capabilities are unknown; label first check as "检查"/"Check"; friendly manual-install title
{
  assert.equal(herdrLogic.shouldOfferHerdrInstall(null), false)
  assert.equal(herdrLogic.shouldOfferHerdrInstall({ herdr: 'unknown' }), false)
  assert.equal(herdrLogic.shouldOfferHerdrInstall({ herdr: '' }), false)
  assert.equal(herdrLogic.shouldOfferHerdrInstall({ herdr: 'missing' }), true)
  assert.equal(herdrLogic.shouldOfferHerdrInstall({ herdr: 'installed', herdr_version: '0.9.4' }), true)
  assert.equal(herdrLogic.shouldOfferHerdrInstall({ herdr: 'installed', herdr_version: '0.9.5' }), false)

  assert.match(badgeSrc, /caps\?\.checked_at \? t\('hostCaps\.checkNow'\) : t\('hostCaps\.checkFirst'\)/)
  i18nMod.setLang('zh-CN')
  assert.equal(i18nMod.t('herdrInstall.unavailableTitle'), '在主机上手动安装 herdr')
  assert.equal(i18nMod.t('hostCaps.checkFirst'), '检查')
  i18nMod.setLang('en')
  assert.equal(i18nMod.t('herdrInstall.unavailableTitle'), 'Install herdr manually on the host')
  assert.equal(i18nMod.t('hostCaps.checkFirst'), 'Check')
}

// 058: Corrald consent note aligns numbers and passes UI language to readme API
{
  i18nMod.setLang('zh-CN')
  assert.match(i18nMod.t('corrald.consentNote', { size: 5 }), /5 MB.*50 MB/)
  i18nMod.setLang('en')
  assert.match(i18nMod.t('corrald.consentNote', { size: 5 }), /5 MB.*50 MB/)
  assert.match(corraldDlgSrc, /getCorraldReadme\(signal, getLang\(\)\)/)
}

// 075: HostEdit separates saved connection form and immediate tools tab with consistent width
{
  assert.match(hostEditSrc, /role="tablist"/)
  assert.match(hostEditSrc, /t\('host\.tab\.connection'\)/)
  assert.match(hostEditSrc, /t\('host\.tab\.tools'\)/)
  assert.match(hostEditSrc, /t\('host\.toolsImmediateHint'\)/)
  assert.match(appCss, /\.page-form > \.host-caps-sec \{ max-width: 560px; \}/)
}

// 076: HostEdit tracks generated keys and prompts before leaving with unused generated keys
{
  assert.match(hostEditSrc, /generatedKeyIds/)
  assert.match(hostEditSrc, /t\('host\.unusedKeyTitle'\)/)
  assert.match(hostEditSrc, /deleteUnusedAndLeave/)
}

// 087: HostRow always renders visible ⋯ button (not hidden with is-sr-focus on phones) and opens sheet on touch
{
  const hostRowSrc = hostsSrc.slice(hostsSrc.indexOf('function HostRow('))
  assert.ok(!hostRowSrc.includes('is-sr-focus'), 'HostRow ⋯ button must remain visible on phones')
  assert.match(hostRowSrc, /sheet: coarse/)
}

// 047: Duplicate host name warning + disambiguation suffix for identical name+target hosts
{
  const list = [
    { id: 1, name: 'replay-box', username: 'alice', address: '127.0.0.1', port: 2222, last_connected_at: 100 },
    { id: 2, name: 'replay-box', username: 'alice', address: '127.0.0.1', port: 2222, last_connected_at: 0 },
    { id: 3, name: 'unique-box', username: 'bob', address: '10.0.0.2', port: 22, last_connected_at: 50 },
  ]
  assert.equal(hostsLogic.hasDuplicateHostName('replay-box', '127.0.0.1', list), 'replay-box')
  assert.equal(hostsLogic.hasDuplicateHostName('replay-box', '127.0.0.1', list, 1), 'replay-box')
  assert.equal(hostsLogic.hasDuplicateHostName('unique-box', '10.0.0.2', list, 3), null)
  assert.equal(hostsLogic.hasDuplicateHostName('', 'replay-box', list), 'replay-box')

  const dOpts = {
    relTime: (ts) => `${ts}s ago`,
    lastConnectedLabel: (w) => `Connected ${w}`,
    neverConnectedLabel: 'Never connected',
  }
  assert.equal(hostsLogic.hostDisambiguationText(list[0], list, dOpts), 'Connected 100s ago')
  assert.equal(hostsLogic.hostDisambiguationText(list[1], list, dOpts), 'Never connected')
  assert.equal(hostsLogic.hostDisambiguationText(list[2], list, dOpts), '')

  // Identical never-connected duplicates append #id
  const twinList = [
    { id: 10, name: 'dup', username: 'alice', address: '127.0.0.1', port: 22, last_connected_at: 0 },
    { id: 11, name: 'dup', username: 'alice', address: '127.0.0.1', port: 22, last_connected_at: 0 },
  ]
  assert.equal(hostsLogic.hostDisambiguationText(twinList[0], twinList, dOpts), 'Never connected · #10')
  assert.equal(hostsLogic.hostDisambiguationText(twinList[1], twinList, dOpts), 'Never connected · #11')
}

// 065: Adding a new host hands off to HostsPage for toast + Connect action + row highlight
{
  const created = { id: 42, name: 'prod-a' }
  hostsLogic.rememberJustAddedHost(created)
  assert.deepEqual(hostsLogic.consumeJustAddedHost(), created)
  assert.equal(hostsLogic.consumeJustAddedHost(), null)
  assert.match(hostEditSrc, /rememberJustAddedHost\(created\)/)
  assert.match(hostsSrc, /consumeJustAddedHost\(\)/)
  assert.match(hostsSrc, /is-just-added/)
}

// 084: Login forgot-password hint, signed-out toast, mobile Settings Home sign-out entry
{
  assert.match(authSrc, /t\('login\.forgotHint'\)/)
  assert.match(appSrc, /toast\(t\('nav\.signedOut'\)\)/)
  assert.match(settingsSrc, /data-settings-section="signOut"/)
  assert.match(settingsSrc, /void signOut\(setMe, toast\)/)
}

// 085: Keys page unified with Hosts layout and delete confirm names key + affected hosts
{
  i18nMod.setLang('zh-CN')
  const unused = pageText.buildDeleteKeyConfirm({
    keyId: 1,
    keyName: 'dev-key',
    hosts: [{ name: 'box1', auth: 'password', credential_id: null }],
    tr: (k, p) => i18nMod.t(k, p),
  })
  assert.equal(unused.title, '删除密钥「dev-key」？')
  assert.equal(unused.usedCount, 0)
  assert.match(unused.body, /没有主机使用/)

  const used = pageText.buildDeleteKeyConfirm({
    keyId: 5,
    keyName: 'prod-key',
    hosts: [
      { id: 1, name: 'h1', auth: 'key', credential_id: 5 },
      { id: 2, name: 'h2', auth: 'key', credential_id: 5 },
    ],
    tr: (k, p) => i18nMod.t(k, p),
  })
  assert.equal(used.title, '删除密钥「prod-key」？')
  assert.equal(used.usedCount, 2)
  assert.equal(used.usedHosts.length, 2)
  assert.match(used.body, /2 台主机.*h1、h2.*更换后再删除/)

  const unknown = pageText.buildDeleteKeyConfirm({
    keyId: 5,
    keyName: 'prod-key',
    hosts: null,
    tr: (k, p) => i18nMod.t(k, p),
  })
  assert.equal(unknown.usedCount, null)
  assert.match(unknown.body, /阻止删除/)

  assert.match(keysSrc, /className="hosts-page keys-page"/)
  assert.match(keysSrc, /buildDeleteKeyConfirm/)
}

// Verify all newly introduced i18n keys exist in both zh and en
for (const key of [
  'login.forgotHint',
  'nav.signedOut',
  'hosts.openMenu',
  'hosts.newHerdrSession',
  'hosts.newTmuxSession',
  'hosts.newPlainSession',
  'hosts.addedToast',
  'hosts.savedToast',
  'hosts.deleted',
  'hosts.neverConnected',
  'hosts.deleteBodyPassword',
  'hosts.deleteActiveBoth',
  'hosts.deleteActiveSessions',
  'hosts.deleteActiveForwards',
  'hosts.deleteImpactBoth',
  'hosts.deleteImpactPlain',
  'hosts.deleteImpactMux',
  'hosts.deleteImpactIdle',
  'hosts.deleteKeepKeys',
  'hosts.deleteResult.title',
  'hosts.deleteResult.vscodeRemoveUnreachable',
  'connect.passwordFailed',
  'host.installKeyNew',
  'host.duplicateNameWarn',
  'host.tab.connection',
  'host.tab.tools',
  'host.toolsImmediateHint',
  'host.unusedKeyTitle',
  'host.unusedKeyBody',
  'host.unusedKeyKeep',
  'host.unusedKeyDelete',
  'hostCaps.checkFirst',
  'hostCaps.agentsNoneRunning',
  'keys.deleteTitle',
  'keys.deleteBodyUnused',
  'keys.deleteBodyUsed',
  'keys.deletedToast',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replaceAll('.', '\\.')}':`, 'g')) ?? []
  assert.equal(matches.length, 2, `expected both zh and en entries for ${key}`)
}

console.log('ux-hosts1: all tests passed')
