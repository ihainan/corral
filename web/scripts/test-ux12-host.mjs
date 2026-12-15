// Regression tests for ux12 host-adding and connection fixes (B01..B18, D09..D14).
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}) {
  let code = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    code = code.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText: js } = ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }
globalThis.window = { location: { origin: 'https://corral.example' } }

const i18nUrl = loadTs('../src/i18n.ts')
const apiUrl = loadTs('../src/api.ts', { './i18n': i18nUrl })
const pageTextUrl = loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl, '../api': apiUrl })
const herdrLogicUrl = loadTs('../src/terminal/herdrInstallLogic.ts')
const connectLogicUrl = loadTs('../src/connectLogic.ts')
const tmuxRowStubUrl = `data:text/javascript;base64,${Buffer.from('export function usefulSessionTitle(s){return s||""}').toString('base64')}`
const hostsLogicUrl = loadTs('../src/pages/hostsLogic.ts', { '../terminal/tmuxRow': tmuxRowStubUrl })

const i18n = await import(i18nUrl)
const { ApiError } = await import(apiUrl)
const pageText = await import(pageTextUrl)
const herdrLogic = await import(herdrLogicUrl)
const connectLogic = await import(connectLogicUrl)
const hostsLogic = await import(hostsLogicUrl)

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const i18nSrc = readSrc('../src/i18n.ts')
const hostEditSrc = readSrc('../src/pages/HostEdit.tsx')
const hostsSrc = readSrc('../src/pages/Hosts.tsx')
const keysSrc = readSrc('../src/pages/Keys.tsx')
const connectSrc = readSrc('../src/connect.tsx')
const herdrDlgSrc = readSrc('../src/components/HerdrInstallDialog.tsx')
const hostKeyDlgSrc = readSrc('../src/components/HostKeyDialog.tsx')

// B01: parseHostAddressInput handles ssh:// prefix and reports accurate split toast keys
{
  const p1 = pageText.parseHostAddressInput('ssh://alice@example.com:2222')
  assert.deepEqual(p1, {
    changed: true,
    address: 'example.com',
    username: 'alice',
    port: '2222',
    strippedScheme: true,
  })
  assert.equal(pageText.addressSplitToastKey(p1), 'host.addressSplit')

  const p2 = pageText.parseHostAddressInput('SSH://bob@10.0.0.5/')
  assert.deepEqual(p2, {
    changed: true,
    address: '10.0.0.5',
    username: 'bob',
    port: undefined,
    strippedScheme: true,
  })
  assert.equal(pageText.addressSplitToastKey(p2), 'host.addressSplitUser')

  const p3 = pageText.parseHostAddressInput('example.com:2200')
  assert.deepEqual(p3, {
    changed: true,
    address: 'example.com',
    username: undefined,
    port: '2200',
    strippedScheme: false,
  })
  assert.equal(pageText.addressSplitToastKey(p3), 'host.addressSplitPort')

  const p4 = pageText.parseHostAddressInput('ssh://example.com')
  assert.deepEqual(p4, {
    changed: true,
    address: 'example.com',
    username: undefined,
    port: undefined,
    strippedScheme: true,
  })
  assert.equal(pageText.addressSplitToastKey(p4), null)

  const p5 = pageText.parseHostAddressInput('ssh://alice@[2001:db8::1]:2222')
  assert.deepEqual(p5, {
    changed: true,
    address: '2001:db8::1',
    username: 'alice',
    port: '2222',
    strippedScheme: true,
  })

  const p6 = pageText.parseHostAddressInput('example.com')
  assert.equal(p6.changed, false)
}

// B03: saveAnyway uses current formBody(a) (including updated tmux_socket and name), not stale check.body
{
  const saveAnywayBlock = hostEditSrc.slice(
    hostEditSrc.indexOf('const saveAnyway = () => {'),
    hostEditSrc.indexOf('const checkedOf = useRef'),
  )
  assert.match(saveAnywayBlock, /formBody\(a\)/)
  assert.match(saveAnywayBlock, /checkFields\(a\)/)
  assert.ok(!saveAnywayBlock.includes('check.body'), 'saveAnyway must not reuse stale check.body')
}

// B04: Keys.tsx ImportDialog clears previous private key when a subsequent file pick fails
{
  const readKeyBlock = keysSrc.slice(
    keysSrc.indexOf('const readKey = async'),
    keysSrc.indexOf('const onDrop ='),
  )
  const setPkClearMatches = readKeyBlock.match(/setPk\(''\)/g) ?? []
  assert.equal(setPkClearMatches.length, 3, 'readKey must clear pk on size, read error, and .pub file')
}

// B05: ApiError.human localizes wrong_passphrase, missing_passphrase, and invalid_private_key in zh-CN & en
{
  const wrongPass = new ApiError(422, 'invalid_field', 'incorrect passphrase', { field: 'passphrase', reason: 'wrong_passphrase' })
  const missingPass = new ApiError(422, 'invalid_field', 'this key needs its passphrase', { field: 'passphrase', reason: 'missing_passphrase' })
  const badKey = new ApiError(422, 'invalid_field', 'not a valid private key', { field: 'private_key', reason: 'invalid_private_key' })

  i18n.setLang('zh-CN')
  assert.match(wrongPass.human, /口令不对/)
  assert.match(missingPass.human, /口令/)
  assert.match(badKey.human, /私钥/)

  i18n.setLang('en')
  assert.match(wrongPass.human, /Incorrect passphrase/)
  assert.match(missingPass.human, /encrypted.*passphrase/i)
  assert.match(badKey.human, /Not a valid private key/)
}

// B06: ImportDialog passphrase field displays encryption storage hint
{
  assert.match(keysSrc, /hint=\{t\('keys\.passphraseHint'\)\}/)
}

// B07: formatKeyOptionLabel disambiguates duplicate key names using fingerprint suffix or timestamp
{
  const k1 = { name: 'dev key', fingerprint: 'SHA256:abcdefgh12345678', created_at: 1700000000 }
  const k2 = { name: 'dev key', fingerprint: 'SHA256:zzzzzzzz99998888', created_at: 1700000100 }
  assert.equal(pageText.formatKeyOptionLabel(k1, [k1, k2]), 'dev key (…12345678)')
  assert.equal(pageText.formatKeyOptionLabel(k2, [k1, k2]), 'dev key (…99998888)')
  const kNoFp1 = { name: 'dup', fingerprint: '', created_at: 1700000000 }
  const kNoFp2 = { name: 'dup', fingerprint: '', created_at: 1700003600 }
  assert.notEqual(
    pageText.formatKeyOptionLabel(kNoFp1, [kNoFp1, kNoFp2]),
    pageText.formatKeyOptionLabel(kNoFp2, [kNoFp1, kNoFp2]),
  )
  assert.match(hostEditSrc, /formatKeyOptionLabel\(k, keys\)/)
}

// B08: HostEdit tracks installed key targets, warns about authorized_keys on cancel, and handles delete failures
{
  assert.match(hostEditSrc, /installedKeyTargets/)
  assert.match(hostEditSrc, /host\.unusedKeyInstalledTitle/)
  assert.match(hostEditSrc, /host\.unusedKeyInstalledBody/)
  assert.match(hostEditSrc, /host\.unusedKeyDeleteFailed/)
  assert.match(hostEditSrc, /leaveDeleteError/)
}

// B10 & B11: Unified HostKeyDialog across connect.tsx, HostEdit.tsx, and HerdrInstallDialog.tsx
{
  assert.match(hostKeyDlgSrc, /export function HostKeyConfirmBody/)
  assert.match(hostKeyDlgSrc, /export function HostKeyDialog/)
  assert.match(connectSrc, /verify_first_use:\s*true/)
  assert.match(connectSrc, /e\.code === 'host_key_unknown'/)
  assert.match(connectSrc, /<HostKeyDialog/)
  assert.match(hostEditSrc, /verify_first_use:\s*true/)
  assert.match(hostEditSrc, /check\.c\.stage !== 'hostkey'/)
  assert.match(hostEditSrc, /<HostKeyDialog/)
  assert.match(herdrDlgSrc, /<HostKeyConfirmBody/)
  assert.match(herdrDlgSrc, /hostkey\.trustInstall/)
  assert.match(herdrDlgSrc, /verifyFirstUse:\s*true/)
  assert.equal(
    herdrLogic.classifyHerdrInstallView({ available: true, state: 'failed', error: 'host_key_unknown', got: 'SHA256:abc' }),
    'hostkey',
  )
}

// B12 & B13: auth_not_offered and auth_interactive_required are localized and handled without password retry loop
{
  const notOfferedPw = new ApiError(422, 'auth_not_offered', 'not offered', { auth: 'ask' })
  const notOfferedKey = new ApiError(422, 'auth_not_offered', 'not offered', { auth: 'key' })
  const interactiveErr = new ApiError(422, 'auth_interactive_required', 'interactive')

  i18n.setLang('zh-CN')
  assert.match(notOfferedPw.human, /关闭了密码登录/)
  assert.match(notOfferedKey.human, /不接受密钥登录/)
  assert.match(interactiveErr.human, /验证码/)
  assert.match(pageText.checkText({ ok: false, stage: 'auth', reason: 'interactive_required', login_tested: true }, 'password'), /验证码/)

  i18n.setLang('en')
  assert.match(notOfferedPw.human, /password sign-in disabled/i)
  assert.match(notOfferedKey.human, /does not accept key sign-in/i)
  assert.match(interactiveErr.human, /interactive authentication/i)
  assert.equal(herdrLogic.herdrErrorKey('auth_not_offered'), 'herdrInstall.err.authNotOffered')
  assert.equal(herdrLogic.herdrErrorKey('auth_interactive_required'), 'herdrInstall.err.authInteractive')
  assert.match(connectSrc, /e\.code === 'auth_not_offered'/)
  assert.match(connectSrc, /e\.code === 'auth_interactive_required'/)
}

// B14: checkText distinguishes SSH algorithm mismatch and connection reset from generic handshake
{
  i18n.setLang('zh-CN')
  assert.match(pageText.checkText({ ok: false, stage: 'ssh', reason: 'algo', login_tested: false }, 'key'), /算法不兼容/)
  assert.match(pageText.checkText({ ok: false, stage: 'ssh', reason: 'reset', login_tested: false }, 'key'), /断开或重置/)
  i18n.setLang('en')
  assert.match(pageText.checkText({ ok: false, stage: 'ssh', reason: 'algo', login_tested: false }, 'key'), /algorithm mismatch/i)
  assert.match(pageText.checkText({ ok: false, stage: 'ssh', reason: 'reset', login_tested: false }, 'key'), /closed or reset/i)
}

// B16 & Review #7: connect.tsx notifies and offers switch action when clicking another host while connecting,
// and cancels via attempt counter (NEVER AbortController/abort()) so a late session ID still triggers DELETE cleanup.
{
  assert.match(connectSrc, /connect\.busyOther/)
  assert.match(connectSrc, /connect\.switchTo/)
  assert.ok(!connectSrc.includes('AbortController'), 'connect.tsx must not abort POST /api/sessions')
  assert.ok(!connectSrc.includes('.abort()'), 'connect.tsx must not call abort() on session open')
  assert.match(connectSrc, /if \(mine !== attempt\.current\)\s*\{[\s\S]*?DELETE[\s\S]*?\/api\/sessions\//)
}

// Review #6: First-use & changed host key confirmation handles retry-password, auth_not_offered, and auth_interactive_required.
{
  const host = { id: 7, name: 'ask-box', address: '10.0.0.1', port: 22, username: 'alice', auth: 'ask' }
  const retry = connectLogic.resolveHostKeyConfirmResult('retry-password', {
    host,
    accept: 'SHA256:abc',
    choice: { kind: 'shell' },
    passwordFailedText: '密码不对',
  })
  assert.deepEqual(retry, {
    kind: 'password',
    host,
    accept: 'SHA256:abc',
    keepCorrald: undefined,
    choice: { kind: 'shell' },
    initialError: '密码不对',
  })

  const notOffered = connectLogic.resolveHostKeyConfirmResult(
    { fatal: '这台主机关闭了密码登录', openSettings: true },
    { host, accept: 'SHA256:abc', passwordFailedText: '密码不对' },
  )
  assert.deepEqual(notOffered, {
    kind: 'password',
    host,
    accept: 'SHA256:abc',
    keepCorrald: undefined,
    choice: undefined,
    initialFatal: { message: '这台主机关闭了密码登录', openSettings: true },
  })

  const interactive = connectLogic.resolveHostKeyConfirmResult(
    { fatal: '此主机需要交互式验证' },
    { host, accept: 'SHA256:abc', keepCorrald: false, passwordFailedText: '密码不对' },
  )
  assert.deepEqual(interactive, {
    kind: 'password',
    host,
    accept: 'SHA256:abc',
    keepCorrald: false,
    choice: undefined,
    initialFatal: { message: '此主机需要交互式验证', openSettings: undefined },
  })

  assert.equal(
    connectLogic.resolveHostKeyConfirmResult('done', { host, accept: 'SHA256:abc', passwordFailedText: '密码不对' }),
    null,
  )

  assert.match(connectSrc, /const confirmHostKey = async/)
  assert.match(connectSrc, /resolveHostKeyConfirmResult\(r,/)
  assert.match(connectSrc, /initialError=\{p\.initialError\}/)
  assert.match(connectSrc, /initialFatal=\{p\.initialFatal\}/)
}

// Review #3 & #5 (frontend): rotation_needs_login / save_failed check text and unpinned-host-key toast hint.
{
  i18n.setLang('zh-CN')
  assert.match(
    pageText.checkText({ ok: false, stage: 'hostkey', reason: 'rotation_needs_login', login_tested: false }, 'ask'),
    /指纹尚未更新/,
  )
  assert.match(
    pageText.checkText({ ok: false, stage: 'hostkey', reason: 'save_failed', login_tested: true }, 'password'),
    /未能保存主机指纹/,
  )
  i18n.setLang('en')
  assert.match(
    pageText.checkText({ ok: false, stage: 'hostkey', reason: 'rotation_needs_login', login_tested: false }, 'ask'),
    /fingerprint has not been updated/i,
  )
  assert.match(
    pageText.checkText({ ok: false, stage: 'hostkey', reason: 'save_failed', login_tested: true }, 'password'),
    /Could not save the host key fingerprint/i,
  )

  hostsLogic.rememberJustAddedHost({ id: 9, name: 'box' })
  assert.equal(hostsLogic.consumeJustAddedHostKeyNotPinned(), false)
  hostsLogic.rememberJustAddedHost({ id: 9, name: 'box' })
  hostsLogic.rememberJustAddedHostKeyNotPinned()
  assert.equal(hostsLogic.consumeJustAddedHostKeyNotPinned(), true)
  assert.equal(hostsLogic.consumeJustAddedHostKeyNotPinned(), false)
  hostsLogic.consumeJustAddedHost()
  assert.match(hostEditSrc, /rememberJustAddedHostKeyNotPinned\(\)/)
  assert.match(hostsSrc, /hosts\.addedHostKeyNotPinnedToast/)
  assert.match(hostEditSrc, /hosts\.savedHostKeyNotPinnedToast/)
}

// B17: HostEdit labels untrusted jump hosts and provides inline trust action
{
  assert.match(hostEditSrc, /host\.jumpUntrustedTag/)
  assert.match(hostEditSrc, /host\.jumpUntrustedHint/)
  assert.match(hostEditSrc, /verifyJumpHost/)
  assert.match(hostEditSrc, /pin_host_key:\s*true/)
}

// B18: Jump host errors distinguish hop 1 (gateway -> jump) vs hop 2 (jump -> target)
{
  const hop1Err = new ApiError(502, 'jump_failed', 'fail', { hop: 'jump', reason: 'refused' })
  const hop2Err = new ApiError(502, 'jump_failed', 'fail', { hop: 'target', reason: 'refused' })
  i18n.setLang('zh-CN')
  assert.match(hop1Err.human, /无法连接到跳板机/)
  assert.match(hop2Err.human, /已连上跳板机，但从跳板机连不上目标主机/)
  assert.match(pageText.checkText({ ok: false, stage: 'jump', reason: 'refused', jump_hop: 'jump', login_tested: false }, 'key'), /连不上跳板机/)
  assert.match(pageText.checkText({ ok: false, stage: 'jump', reason: 'refused', jump_hop: 'target', login_tested: false }, 'key'), /已连上跳板机/)

  i18n.setLang('en')
  assert.match(hop1Err.human, /Could not connect to the jump host/)
  assert.match(hop2Err.human, /Connected to the jump host, but could not reach the target host/)
  assert.match(pageText.checkText({ ok: false, stage: 'jump', reason: 'timeout', jump_hop: 'jump', login_tested: false }, 'key'), /Connecting to the jump host timed out/)
  assert.match(pageText.checkText({ ok: false, stage: 'jump', reason: 'timeout', jump_hop: 'target', login_tested: false }, 'key'), /Connected to the jump host, but connecting to the target host timed out/)
}

// D09, D10, D11, D12, D14: UX guidance copy and key-generation handoff
{
  assert.match(hostEditSrc, /t\('host\.newIntro'\)/)
  assert.match(hostEditSrc, /host\.installKeyNewRecommended/)
  assert.match(hostEditSrc, /host\.usernameSharedHint/)
  assert.match(keysSrc, /keys\.installOnHost/)
  assert.match(keysSrc, /keys\.addHostWithKey/)
  assert.match(hostEditSrc, /new URLSearchParams\(window\.location\.search\)\.get\('key'\)/)

  i18n.setLang('zh-CN')
  assert.match(i18n.t('host.addressPlaceholder'), /dev\.example\.com/)
  assert.doesNotMatch(i18n.t('host.addressPlaceholder'), /@|:22/)
  i18n.setLang('en')
  assert.match(i18n.t('host.addressPlaceholder'), /dev\.example\.com/)
  assert.doesNotMatch(i18n.t('host.addressPlaceholder'), /@|:22/)
}

// Verify every new i18n key exists in both zh-CN and en
for (const key of [
  'error.auth_not_offered_password',
  'error.auth_not_offered_key',
  'error.auth_interactive_required',
  'error.jump_failed_jump',
  'error.jump_failed_target',
  'reason.handshake_algo',
  'reason.handshake_reset',
  'connect.busyOther',
  'connect.switchTo',
  'connect.openHostSettings',
  'connect.editJumpHost',
  'connect.reason.handshake_algo',
  'connect.reason.handshake_reset',
  'hostkey.trustInstall',
  'hostkey.trustTest',
  'hostkey.trustSave',
  'hostkey.firstTitle',
  'hostkey.firstBody',
  'hostkey.firstFingerprint',
  'hostkey.firstTrustConnect',
  'hostkey.firstTrustContinue',
  'hostkey.firstTrustSave',
  'hostkey.firstTrustInstall',
  'hostkey.firstTrustJump',
  'hostkey.reviewBtn',
  'host.newIntro',
  'host.installKeyNewRecommended',
  'host.unusedKeyInstalledTitle',
  'host.unusedKeyInstalledBody',
  'host.unusedKeyDeleteFailed',
  'host.check.ssh.algo',
  'host.check.ssh.reset',
  'hosts.addedHostKeyNotPinnedToast',
  'hosts.savedHostKeyNotPinnedToast',
  'host.check.hostkey.unknown',
  'host.check.hostkey.rotation_needs_login',
  'host.check.hostkey.save_failed',
  'host.check.auth.interactive_required',
  'host.check.jump.jump',
  'host.check.jump.jump.refused',
  'host.check.jump.jump.timeout',
  'host.check.jump.jump.dns',
  'host.check.jump.jump.unreachable',
  'host.check.jump.jump.handshake',
  'host.check.jump.jump.handshake_algo',
  'host.check.jump.jump.handshake_reset',
  'host.check.jump.jump.bad_key',
  'host.check.jump.target',
  'host.check.jump.target.refused',
  'host.check.jump.target.timeout',
  'host.check.jump.target.dns',
  'host.check.jump.target.unreachable',
  'host.check.jump.trustBtn',
  'host.check.jump.trustedToast',
  'host.jumpUntrustedTag',
  'host.jumpUntrustedHint',
  'host.usernameSharedHint',
  'host.addressSplitUser',
  'host.addressSplitPort',
  'keys.passphraseHint',
  'keys.error.missingPassphrase',
  'keys.error.wrongPassphrase',
  'keys.error.invalidPrivateKey',
  'keys.installOnHost',
  'keys.addHostWithKey',
  'keys.installSelectHost',
  'keys.installSwitchToKey',
  'keys.installDoneSwitched',
  'keys.installDoneAdded',
  'herdrInstall.err.authNotOffered',
  'herdrInstall.err.authInteractive',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replaceAll('.', '\\.')}':`, 'g')) ?? []
  assert.equal(matches.length, 2, `expected both zh and en entries for ${key}`)
}

console.log('ux12-host: all tests passed')
