import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'
import ts from 'typescript-api'

const webDir = dirname(dirname(fileURLToPath(import.meta.url)))
const readSrc = (rel) => readFileSync(join(webDir, rel), 'utf8')

async function loadTS(rel) {
  const { outputText } = ts.transpileModule(readSrc(rel), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const {
  classifyHerdrInstallView,
  formatHerdrPlatform,
  herdrErrorKey,
  herdrStepIndex,
  herdrStepLabelKey,
  isHerdrVersionSupported,
  shouldOfferHerdrInstall,
  submitHerdrInstallRequest,
} = await loadTS('src/terminal/herdrInstallLogic.ts')
const { tmuxInstallCommand } = await loadTS('src/terminal/accessHint.ts')

// 1. View classification across full lifecycle (confirm, running, conflict, unsupported, hostkey, error, succeeded, unavailable).
{
  assert.equal(classifyHerdrInstallView(null), 'loading')
  assert.equal(classifyHerdrInstallView(null, { loadFailed: true }), 'load_error')
  assert.equal(classifyHerdrInstallView({ available: false, state: 'idle' }), 'unavailable')
  assert.equal(classifyHerdrInstallView({ available: true, state: 'idle' }), 'confirm')
  assert.equal(classifyHerdrInstallView({ available: true, state: 'running', step: 'uploading' }), 'running')
  assert.equal(classifyHerdrInstallView({ available: true, state: 'succeeded', installed_version: '0.9.5' }), 'succeeded')
  assert.equal(
    classifyHerdrInstallView({ available: true, state: 'failed', error: 'existing_binary', can_replace: true }),
    'conflict',
  )
  assert.equal(
    classifyHerdrInstallView({ available: true, state: 'failed', error: 'unsupported_platform', os: 'Linux', arch: 'riscv64' }),
    'unsupported',
  )
  assert.equal(
    classifyHerdrInstallView({ available: true, state: 'failed', error: 'unknown_platform' }),
    'unsupported',
  )
  assert.equal(
    classifyHerdrInstallView({ available: true, state: 'failed', error: 'host_key_changed', expected: 'SHA256:a', got: 'SHA256:b' }),
    'hostkey',
  )
  assert.equal(
    classifyHerdrInstallView({ available: true, state: 'failed', error: 'checksum_mismatch' }),
    'error',
  )
  assert.equal(
    classifyHerdrInstallView({ available: true, state: 'failed', error: 'auth_failed' }, { forceConfirm: true }),
    'confirm',
  )
}

// 2. Step labels & progress counter.
{
  assert.equal(herdrStepLabelKey('connecting'), 'herdrInstall.step.connecting')
  assert.equal(herdrStepLabelKey('probing'), 'herdrInstall.step.probing')
  assert.equal(herdrStepLabelKey('uploading'), 'herdrInstall.step.uploading')
  assert.equal(herdrStepLabelKey('verifying'), 'herdrInstall.step.verifying')
  assert.equal(herdrStepLabelKey('refreshing'), 'herdrInstall.step.refreshing')
  assert.equal(herdrStepLabelKey('other'), 'herdrInstall.step.working')
  assert.deepEqual(herdrStepIndex('connecting'), { current: 1, total: 5 })
  assert.deepEqual(herdrStepIndex('uploading'), { current: 3, total: 5 })
  assert.deepEqual(herdrStepIndex('refreshing'), { current: 5, total: 5 })
}

// 3. Error code mapping covers all backend codes cleanly.
{
  const codes = [
    ['herdr_unavailable', 'herdrInstall.err.unavailable'],
    ['unknown_platform', 'herdrInstall.err.unknownPlatform'],
    ['unsupported_platform', 'herdrInstall.err.unsupportedPlatform'],
    ['existing_binary', 'herdrInstall.err.existingBinary'],
    ['home_readonly', 'herdrInstall.err.homeReadonly'],
    ['target_invalid', 'herdrInstall.err.targetInvalid'],
    ['no_space', 'herdrInstall.err.noSpace'],
    ['checksum_mismatch', 'herdrInstall.err.checksumMismatch'],
    ['version_check_failed', 'herdrInstall.err.versionCheckFailed'],
    ['place_failed', 'herdrInstall.err.placeFailed'],
    ['disconnected', 'herdrInstall.err.disconnected'],
    ['auth_failed', 'herdrInstall.err.authFailed'],
    ['install_in_progress', 'herdrInstall.err.inProgress'],
    ['credential_missing', 'herdrInstall.err.credentialMissing'],
    ['credential_unreadable', 'herdrInstall.err.credentialUnreadable'],
    ['target_forbidden', 'herdrInstall.err.targetForbidden'],
    ['jump_failed', 'herdrInstall.err.jumpFailed'],
    ['something_else', 'herdrInstall.err.generic'],
  ]
  for (const [code, want] of codes) {
    assert.equal(herdrErrorKey(code), want, `code=${code}`)
  }
}

// 4. Version comparison and offer eligibility.
{
  assert.equal(isHerdrVersionSupported('0.9.5'), true)
  assert.equal(isHerdrVersionSupported('v0.10.1'), true)
  assert.equal(isHerdrVersionSupported('0.9.4'), false)
  assert.equal(isHerdrVersionSupported(''), false)
  assert.equal(shouldOfferHerdrInstall(null), false)
  assert.equal(shouldOfferHerdrInstall({ herdr: 'missing' }), true)
  assert.equal(shouldOfferHerdrInstall({ herdr: 'unknown' }), false)
  assert.equal(shouldOfferHerdrInstall({ herdr: 'installed', herdr_version: '0.9.4' }), true)
  assert.equal(shouldOfferHerdrInstall({ herdr: 'installed', herdr_version: '0.9.5' }), false)
}

// 5. Distro-aware tmux manual install command (tmux is never auto-installed).
{
  assert.equal(tmuxInstallCommand('Darwin', ''), 'brew install tmux')
  assert.equal(tmuxInstallCommand('Linux', 'ubuntu'), 'sudo apt install tmux')
  assert.equal(tmuxInstallCommand('Linux', 'debian'), 'sudo apt install tmux')
  assert.equal(tmuxInstallCommand('Linux', 'fedora'), 'sudo dnf install tmux')
  assert.equal(tmuxInstallCommand('Linux', 'rocky'), 'sudo dnf install tmux')
  assert.equal(tmuxInstallCommand('Linux', 'arch'), 'sudo pacman -S tmux')
  assert.equal(tmuxInstallCommand('Linux', 'alpine'), 'sudo apk add tmux')
  assert.equal(tmuxInstallCommand('Linux', 'opensuse-leap'), 'sudo zypper install tmux')
  assert.match(tmuxInstallCommand('Linux', ''), /apt install tmux[\s\S]*dnf install tmux[\s\S]*apk add tmux/)
}

// 6. All four UI entry points share the exact same HerdrInstallDialog component.
{
  const entryFiles = [
    'src/components/AccessTierBadge.tsx', // tier badge detail + HostCapabilitiesSection (HostEdit)
    'src/pages/OpenPicker.tsx',           // OpenPicker suggestion row + inline tier details
    'src/pages/Terminal.tsx',             // plain terminal banner + terminal tier badge
    'src/pages/AgentsChat.tsx',           // Agents empty state
    'src/terminal/newAgent.tsx',          // NewAgentDialog when no tmux/herdr session is open
  ]
  for (const rel of entryFiles) {
    const src = readSrc(rel)
    assert.ok(
      src.includes("HerdrInstallDialog"),
      `${rel} must invoke the unified HerdrInstallDialog component`,
    )
    assert.ok(
      src.includes("<HerdrInstallDialog"),
      `${rel} must render <HerdrInstallDialog />`,
    )
  }
}

// 7. Responsive layout & touch target contract (390 phone bottom sheet, >= 44px targets, no horizontal overflow).
{
  const css = readSrc('src/styles/app.css')
  assert.ok(css.includes('.herdr-install-dialog'), 'missing .herdr-install-dialog rule')
  assert.ok(css.includes('@media (max-width: 520px)'), 'missing mobile bottom sheet media query')
  assert.ok(css.includes('.overlay.sheet-mode > .dialog'), 'missing bottom sheet dialog styling')
  assert.ok(css.includes('.herdr-install-dialog .dialog-actions > .btn { min-height: 44px; min-width: 44px; }'), 'missing 44px touch target rule for installer dialog buttons')
  assert.ok(css.includes('.herdr-install-detail') && css.includes('overflow-wrap: anywhere'), 'missing wrapping for installer error details')
  assert.ok(/@media \(pointer: coarse\) \{[^}]*\.host-caps-herdr-btn[^{]*\{ min-height: 44px; min-width: 44px; \}/.test(css), 'missing 44px touch target (touch only) for host capabilities herdr button')
}

// 8. Regression (fix1 #4): password input is ALWAYS cleared when POST fails (network error or API error).
{
  let pwState = 'super-secret-once'
  let sentBody = null
  await assert.rejects(
    submitHerdrInstallRequest({
      password: pwState,
      clearPassword: () => {
        pwState = ''
      },
      post: async (body) => {
        sentBody = body
        throw new TypeError('Failed to fetch')
      },
    }),
    /Failed to fetch/,
  )
  assert.equal(sentBody?.password, 'super-secret-once', 'POST body should still send the entered password once')
  assert.equal(pwState, '', 'password input must be cleared even when POST fails with network error')

  let pwState2 = 'another-secret'
  await assert.rejects(
    submitHerdrInstallRequest({
      password: pwState2,
      replace: true,
      clearPassword: () => {
        pwState2 = ''
      },
      post: async () => {
        throw new Error('500 internal error')
      },
    }),
    /500 internal error/,
  )
  assert.equal(pwState2, '', 'password input must be cleared even when POST fails with server error')

  const dlgSrc = readSrc('src/components/HerdrInstallDialog.tsx')
  assert.ok(
    dlgSrc.includes('submitHerdrInstallRequest') && dlgSrc.includes("clearPassword: () => setPassword('')"),
    'HerdrInstallDialog must clear password unconditionally via submitHerdrInstallRequest',
  )
}

// 9. Regression (fix2 #1): allowlisted "other" platform values never display "other" or raw strings.
{
  assert.equal(formatHerdrPlatform({ os: 'Linux', arch: 'riscv64', machine: 'riscv64' }), 'Linux · riscv64')
  assert.equal(formatHerdrPlatform({ os: 'macOS', arch: 'arm64' }), 'macOS · arm64')
  assert.equal(formatHerdrPlatform({ os: 'other', arch: 'other', machine: 'other' }), '')
  assert.equal(formatHerdrPlatform({ os: 'Linux', arch: 'other', machine: 'other' }), '')
  assert.equal(formatHerdrPlatform({ os: 'other', arch: 'amd64', machine: 'x86_64' }), '')
  assert.equal(formatHerdrPlatform({ os: '', arch: '' }), '')
  const dlgSrc = readSrc('src/components/HerdrInstallDialog.tsx')
  assert.ok(
    dlgSrc.includes('formatHerdrPlatform(status)') && dlgSrc.includes("t('herdrInstall.unsupportedOtherBody')"),
    'HerdrInstallDialog must use formatHerdrPlatform and unsupportedOtherBody for allowlisted other values',
  )
}

console.log('herdr-install tests: ok')
