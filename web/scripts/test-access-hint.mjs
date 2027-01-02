import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const logicPath = fileURLToPath(new URL('../src/terminal/accessHint.ts', import.meta.url))
const logicSrc = readFileSync(logicPath, 'utf8')
const { outputText } = ts.transpileModule(logicSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  ASK_AUTH_MISSING_KEYS,
  CREDENTIAL_NAME_MAX,
  HERDR_INSTALL_CMD,
  PLAIN_HINT_STORAGE_KEY,
  agentsEmptyMessageKey,
  applySessionFallbackMeta,
  canCreateAgentInSessions,
  classifyAgentsEmptyState,
  clearPlainHintMemory,
  createSessionInfoGuard,
  dismissPlainHintHost,
  generatedKeyName,
  hostExperienceLevel,
  installHintSyncSeq,
  isCorraldEffectivelyRunning,
  isPlainHintDismissed,
  isSessionFallbackMeta,
  plainTerminalBannerModel,
  readDismissedPlainHosts,
  restorePlainHintHost,
  sessionExperienceLevel,
  shouldShowInstallSuggestions,
  shouldShowPickerHerdrHint,
  shouldShowPlainHint,
  syncHostInstallHintMuted,
  tierBadgeKey,
  tierMissingItems,
  tmuxInstallCommand,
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
  clearPlainHintMemory()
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
  clearPlainHintMemory()
  const bad = memoryStore({ [PLAIN_HINT_STORAGE_KEY]: '{not-json' })
  assert.deepEqual(readDismissedPlainHosts(bad), [])
  assert.equal(shouldShowPlainHint(plainNoMux, {}, bad), true)
}

// 1b. Storage unavailable / throwing (private mode or QuotaExceededError):
// dismissal stays active in memory for the current page session.
{
  clearPlainHintMemory()
  const failingStore = {
    get: () => {
      throw new Error('SecurityError: storage disabled')
    },
    set: () => {
      throw new Error('QuotaExceededError: storage full')
    },
  }
  const plain7 = { host_id: 7, persistence: 'none', no_mux: true }
  const plain9 = { host_id: 9, persistence: 'none', no_mux: true }
  assert.equal(shouldShowPlainHint(plain7, {}, failingStore), true)
  assert.doesNotThrow(() => dismissPlainHintHost(7, failingStore))
  assert.equal(isPlainHintDismissed(7, failingStore), true)
  assert.equal(shouldShowPlainHint(plain7, {}, failingStore), false)
  assert.equal(shouldShowPlainHint(plain9, {}, failingStore), true)
  assert.deepEqual(readDismissedPlainHosts(failingStore), [7])
  clearPlainHintMemory()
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

// 3. Generated SSH key name truncation respects the 64-character server limit.
{
  assert.equal(generatedKeyName(''), 'corral key')
  assert.equal(generatedKeyName('   '), 'corral key')
  assert.equal(generatedKeyName('devbox'), 'devbox key')

  const ascii60 = 'a'.repeat(60)
  assert.equal(generatedKeyName(ascii60), ascii60 + ' key')
  assert.equal([...generatedKeyName(ascii60)].length, CREDENTIAL_NAME_MAX)

  const ascii64 = 'b'.repeat(64)
  const cutAscii = generatedKeyName(ascii64)
  assert.equal([...cutAscii].length, CREDENTIAL_NAME_MAX)
  assert.equal(cutAscii, 'b'.repeat(60) + ' key')

  const cjk64 = '主'.repeat(64)
  const cutCjk = generatedKeyName(cjk64)
  assert.equal([...cutCjk].length, CREDENTIAL_NAME_MAX)
  assert.equal(cutCjk, '主'.repeat(60) + ' key')

  // Surrogate-pair emoji must be truncated by Unicode code points, never split in half.
  const emoji64 = '🚀'.repeat(64)
  const cutEmoji = generatedKeyName(emoji64)
  assert.equal([...cutEmoji].length, CREDENTIAL_NAME_MAX)
  assert.equal(cutEmoji, '🚀'.repeat(60) + ' key')
}

// 4. Parse i18n.ts zh & en dictionaries and verify copy completeness.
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

// 5. Late fallback WebSocket meta notice updates SessionInfo and monotonic
// sequence guard prevents an older GET /api/sessions response from reverting
// none -> tmux.
{
  clearPlainHintMemory()
  const store = memoryStore()
  const initial = { id: 's1', host_id: 99, persistence: 'tmux', mux_session: 'work', no_mux: false }
  assert.equal(shouldShowPlainHint(initial, {}, store), false)
  assert.equal(isSessionFallbackMeta({ t: 'herdr', workspaces: [] }), false)
  assert.equal(isSessionFallbackMeta({ t: 'meta', persistence: 'none', mux_session: '', no_mux: true }), true)
  const unchanged = applySessionFallbackMeta(initial, { t: 'herdr', workspaces: [] })
  assert.equal(unchanged, initial)
  const updated = applySessionFallbackMeta(initial, { t: 'meta', persistence: 'none', mux_session: '', no_mux: true })
  assert.deepEqual(updated, { id: 's1', host_id: 99, persistence: 'none', mux_session: '', no_mux: true })
  assert.equal(shouldShowPlainHint(updated, {}, store), true)

  // Reproduce review #3 race: pre-fallback loadInfo (#1) finishes AFTER fallback
  // notice and post-fallback loadInfo (#2); stale response must not revert none -> tmux.
  const guard = createSessionInfoGuard()
  let info = initial
  let savedOpen = { kind: 'tmux', name: 'work' }
  const applyFetched = (seq, fetched) => {
    if (!guard.acceptFetch(seq)) return false
    info = fetched
    savedOpen = fetched.persistence === 'none' ? { kind: 'shell' } : { kind: fetched.persistence, name: fetched.mux_session }
    return true
  }

  // Step 1: initial loadInfo starts before fallback.
  const seqPreFallback = guard.beginFetch()
  // Step 2: WS late fallback arrives, bumps sequence, updates state, triggers fresh loadInfo.
  guard.applyFallback()
  info = applySessionFallbackMeta(info, { t: 'meta', persistence: 'none', mux_session: '', no_mux: true })
  savedOpen = { kind: 'shell' }
  const seqPostFallback = guard.beginFetch()
  // Step 3: fresh loadInfo (#2) resolves first.
  assert.equal(applyFetched(seqPostFallback, { id: 's1', host_id: 99, persistence: 'none', mux_session: '', no_mux: true }), true)
  // Step 4: stale loadInfo (#1) resolves late with old tmux payload -> MUST be discarded.
  assert.equal(applyFetched(seqPreFallback, { id: 's1', host_id: 99, persistence: 'tmux', mux_session: 'work', no_mux: false }), false)
  assert.equal(info.persistence, 'none')
  assert.equal(info.no_mux, true)
  assert.equal(shouldShowPlainHint(info, {}, store), true)
  assert.deepEqual(savedOpen, { kind: 'shell' })

  // Also verify stale fetch arriving after applyFallback (even before a new fetch) is discarded.
  const seqBefore = guard.beginFetch()
  guard.applyFallback()
  assert.equal(guard.acceptFetch(seqBefore), false)
  const seqAfter = guard.beginFetch()
  assert.equal(guard.acceptFetch(seqAfter), true)

  // Review #4: queries slower than the 30 s poll. Each response arrives after
  // the next request has started; they must still be applied in order.
  const slow = createSessionInfoGuard()
  const a = slow.beginFetch() // t=0
  const b = slow.beginFetch() // t=30, a still in flight
  assert.equal(slow.acceptFetch(a), true) // t=35
  const c = slow.beginFetch() // t=60, b still in flight
  assert.equal(slow.acceptFetch(b), true) // t=65
  assert.equal(slow.acceptFetch(c), true) // t=95
  // An older response arriving after a newer one was applied is stale.
  const d = slow.beginFetch()
  const e = slow.beginFetch()
  assert.equal(slow.acceptFetch(e), true)
  assert.equal(slow.acceptFetch(d), false)
  // Fallback still cuts everything sent before it, even with no newer apply.
  const f = slow.beginFetch()
  slow.applyFallback()
  const g = slow.beginFetch()
  assert.equal(slow.acceptFetch(f), false)
  assert.equal(slow.acceptFetch(g), true)
  // Unmount: nothing in flight is applied afterwards.
  const h = slow.beginFetch()
  slow.invalidate()
  assert.equal(slow.acceptFetch(h), false)
}

// 6. Plain-terminal banner CSS constraints: 44x44 close touch target, dvh height
// cap with internal scroll, compact single-row collapse when composer is tall,
// and minimum terminal body height.
{
  const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
  assert.match(css, /\.term-plain-hint-close\s*\{\s*width:\s*44px;\s*height:\s*44px;\s*min-width:\s*44px;\s*min-height:\s*44px;\s*\}/)
  assert.match(css, /\.term-plain-hint\s*\{[^}]*max-height:\s*min\(35dvh,/)
  assert.match(css, /\.term-plain-hint-detail\s*\{[^}]*overflow-y:\s*auto;/)
  assert.match(css, /:where\(html\.kb-open\)\s+\.term-root:has\(\.composer\)\s+\.term-plain-hint\s*\{[^}]*flex:\s*none;/)
  assert.match(css, /:where\(html\.kb-open\)\s+\.term-root:has\(\.composer\)\s+\.term-plain-hint-detail\s*\{[^}]*display:\s*none;/)
  assert.match(css, /\.term-root:has\(\.term-plain-hint\)\s+\.term-body\s*\{[^}]*min-height:/)
  assert.match(css, /\.term-root:has\(\.term-plain-hint\):has\(\.composer\)\s+\.term-body\s*\{[^}]*min-height:/)
}

// 7. access2: experience tier classification, badge visibility rules, missing items,
// global + per-host install suggestion gating, bilingual copy, and responsive CSS.
{
  // Host maximum experience level (mirrors Go HostExperienceLevel table).
  assert.equal(
    hostExperienceLevel({ auth: 'key', capabilities: { tmux: 'missing', herdr: 'installed' }, corrald_running: true }),
    'full',
  )
  assert.equal(
    hostExperienceLevel({ auth: 'password', capabilities: { tmux: 'installed', herdr: 'installed' }, corrald_running: false }),
    'standard',
  )
  assert.equal(
    hostExperienceLevel({ auth: 'key', capabilities: { tmux: 'installed', herdr: 'missing' }, corrald_running: true }),
    'standard',
  )
  assert.equal(
    hostExperienceLevel({ auth: 'ask', capabilities: { tmux: 'installed', herdr: 'installed' }, corrald_running: true }),
    'full',
  )
  assert.equal(
    hostExperienceLevel({ auth: 'password', credential_unreadable: true, capabilities: { tmux: 'installed', herdr: 'installed' }, corrald_running: true }),
    'full',
  )
  // Decoupled tierMissingItems still surfaces missing credential/ask guidance even when environment level is full or unknown.
  assert.deepEqual(
    tierMissingItems({ level: 'full', auth: 'password', credential_unreadable: true }).map((x) => x.id),
    ['unreadable'],
  )
  assert.deepEqual(
    tierMissingItems({ level: 'full', auth: 'ask' }).map((x) => x.id),
    ['ask'],
  )
  assert.equal(
    hostExperienceLevel({ auth: 'key', capabilities: { tmux: 'missing', herdr: 'missing' }, corrald_running: true }),
    'basic',
  )
  assert.equal(hostExperienceLevel({ auth: 'key', capabilities: null, corrald_running: false }), '')
  assert.equal(
    hostExperienceLevel({ auth: 'key', capabilities: { tmux: 'unknown', herdr: 'unknown' }, corrald_running: false }),
    '',
  )

  // Session experience level depends on actual open method.
  assert.equal(sessionExperienceLevel({ persistence: 'herdr', auth: 'key', corrald_running: true }), 'full')
  assert.equal(sessionExperienceLevel({ persistence: 'herdr', auth: 'key', corrald_running: false }), 'standard')
  assert.equal(sessionExperienceLevel({ persistence: 'tmux', auth: 'key', corrald_running: true }), 'standard')
  assert.equal(sessionExperienceLevel({ persistence: 'none', auth: 'key', corrald_running: true }), 'basic')
  assert.equal(sessionExperienceLevel({ persistence: 'herdr', auth: 'ask', corrald_running: true }), 'basic')

  // Badge display rules: full/unknown hidden, standard -> tmux, basic -> basic.
  assert.equal(tierBadgeKey('full'), null)
  assert.equal(tierBadgeKey(''), null)
  assert.equal(tierBadgeKey('standard'), 'access.badge.standard')
  assert.equal(tierBadgeKey('basic'), 'access.badge.basic')

  // Missing items list accuracy.
  assert.deepEqual(tierMissingItems({ level: 'full' }), [])
  assert.deepEqual(
    tierMissingItems({ level: 'standard', auth: 'key', tmux: 'installed', herdr: 'missing', corrald_running: false }).map((x) => x.id),
    ['no_herdr', 'no_corrald'],
  )
  assert.deepEqual(
    tierMissingItems({ level: 'standard', auth: 'key', tmux: 'installed', herdr: 'installed', corrald_running: false }).map((x) => x.id),
    ['no_corrald'],
  )
  assert.deepEqual(
    tierMissingItems({ level: 'basic', auth: 'ask', tmux: 'installed', herdr: 'installed', corrald_running: true }).map((x) => x.id),
    ['ask'],
  )
  assert.deepEqual(
    tierMissingItems({ level: 'basic', auth: 'password', credential_unreadable: true, tmux: 'missing', herdr: 'missing' }).map((x) => x.id),
    ['unreadable', 'no_mux'],
  )
  assert.deepEqual(
    tierMissingItems({ level: 'basic', auth: 'key', tmux: 'installed', herdr: 'missing', isPlainSession: true }).map((x) => x.id),
    ['plain_session_mux'],
  )

  // Install commands helper.
  assert.equal(HERDR_INSTALL_CMD, 'curl -fsSL https://herdr.dev/install.sh | sh')
  assert.equal(tmuxInstallCommand('Darwin'), 'brew install tmux')
  assert.equal(tmuxInstallCommand('Linux', 'ubuntu'), 'sudo apt install tmux')
  assert.match(tmuxInstallCommand('Linux'), /apt install tmux[\s\S]*dnf install tmux[\s\S]*apk add tmux/)
  assert.match(tmuxInstallCommand(''), /apt install tmux[\s\S]*dnf install tmux[\s\S]*apk add tmux/)

  // Global (ask/never) and per-host mute gating for plain hint and picker herdr suggestion.
  clearPlainHintMemory()
  const store = memoryStore()
  assert.equal(shouldShowInstallSuggestions({ hostId: 10, globalMode: 'ask', hostMuted: false }, store), true)
  assert.equal(shouldShowInstallSuggestions({ hostId: 10, globalMode: 'never', hostMuted: false }, store), false)
  assert.equal(shouldShowInstallSuggestions({ hostId: 10, globalMode: 'ask', hostMuted: true }, store), false)
  assert.equal(
    shouldShowPlainHint({ host_id: 10, persistence: 'none', no_mux: true }, { globalMode: 'never' }, store),
    false,
  )
  assert.equal(
    shouldShowPlainHint({ host_id: 10, persistence: 'none', no_mux: true }, { hostMuted: true }, store),
    false,
  )
  assert.equal(
    shouldShowPickerHerdrHint({ tmux: true, herdr: false, unknown: false, hostId: 10, globalMode: 'ask', hostMuted: false }, store),
    true,
  )
  assert.equal(
    shouldShowPickerHerdrHint({ tmux: true, herdr: true, unknown: false, hostId: 10, globalMode: 'ask', hostMuted: false }, store),
    false,
  )
  assert.equal(
    shouldShowPickerHerdrHint({ tmux: false, herdr: false, unknown: false, hostId: 10, globalMode: 'ask', hostMuted: false }, store),
    false,
  )
  assert.equal(
    shouldShowPickerHerdrHint({ tmux: true, herdr: false, unknown: false, hostId: 10, globalMode: 'never', hostMuted: false }, store),
    false,
  )
  dismissPlainHintHost(10, store)
  // Item 11: server-authoritative hostMuted=false overrides stale local dismissal;
  // hostMuted=undefined still respects local dismissal before host metadata loads.
  assert.equal(shouldShowInstallSuggestions({ hostId: 10, globalMode: 'ask', hostMuted: undefined }, store), false)
  assert.equal(shouldShowInstallSuggestions({ hostId: 10, globalMode: 'ask', hostMuted: false }, store), true)
  syncHostInstallHintMuted(10, false, undefined, store)
  assert.equal(isPlainHintDismissed(10, store), false)
  assert.equal(shouldShowInstallSuggestions({ hostId: 10, globalMode: 'ask', hostMuted: undefined }, store), true)
  clearPlainHintMemory()

  // Bilingual copy completeness and <= 2 sentence check on access.missing.*.
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
  const zhStart = i18nSrc.indexOf('const zh = {')
  const enStart = i18nSrc.indexOf('const en: Record<Key, string> = {')
  const zhBlock = i18nSrc.slice(zhStart, enStart)
  const enBlock = i18nSrc.slice(enStart)
  const readEntry = (block, key) => {
    const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    const m = new RegExp(`'${escaped}'\\s*:\\s*(['"])((?:\\\\.|(?!\\1).)*)\\1`).exec(block)
    return m ? m[2] : null
  }
  const requiredKeys = [
    'error.credential_unreadable',
    'host.credentialUnreadable',
    'host.credentialUnreadableHint',
    'access.badge.standard',
    'access.badge.basic',
    'access.tier.label',
    'access.tier.full',
    'access.tier.standard',
    'access.tier.basic',
    'access.tier.unknown',
    'access.detail.standardTitle',
    'access.detail.basicTitle',
    'access.detail.nextFull',
    'access.detail.nextStandard',
    'access.missing.unreadableCred',
    'access.missing.askAuth',
    'access.missing.noMux',
    'access.missing.plainSession',
    'access.missing.noHerdr',
    'access.missing.noCorrald',
    'access.act.hostSettings',
    'access.act.reenterCred',
    'access.act.enableCorrald',
    'access.act.muteHost',
    'picker.herdrSuggest',
    'hostCaps.title',
    'hostCaps.checkNow',
    'hostCaps.checkedAt',
    'hostCaps.neverChecked',
    'hostCaps.sysArch',
    'hostCaps.unknown',
    'hostCaps.missing',
    'hostCaps.installedNoVer',
    'hostCaps.installHints',
    'hostCaps.installHintsHint',
    'hostCaps.globalOff',
    'settings.installHints',
    'settings.installHintsHint',
    'settings.installHints.ask',
    'settings.installHints.never',
  ]
  for (const key of requiredKeys) {
    const zhVal = readEntry(zhBlock, key)
    const enVal = readEntry(enBlock, key)
    assert.ok(zhVal, `missing zh key ${key}`)
    assert.ok(enVal, `missing en key ${key}`)
  }
  assert.equal(readEntry(zhBlock, 'access.badge.standard'), '标准')
  assert.equal(readEntry(enBlock, 'access.badge.standard'), 'Standard')
  assert.equal(readEntry(zhBlock, 'access.badge.basic'), '基础')
  assert.equal(readEntry(zhBlock, 'host.credentialUnreadable'), '已保存的密码或密钥无法解密，请重新输入')
  assert.equal(
    readEntry(zhBlock, 'picker.herdrSuggest'),
    '安装 herdr：支持跨窗格的子智能体树与单窗格实时终端。',
  )
  for (const key of [
    'access.missing.unreadableCred',
    'access.missing.askAuth',
    'access.missing.noMux',
    'access.missing.plainSession',
    'access.missing.noHerdr',
    'access.missing.noCorrald',
  ]) {
    const zhSentences = readEntry(zhBlock, key).split('。').filter((s) => s.trim().length > 0)
    assert.ok(zhSentences.length <= 2, `zh ${key} has ${zhSentences.length} sentences (max 2)`)
    const enSentences = readEntry(enBlock, key).split('.').filter((s) => s.trim().length > 0)
    assert.ok(enSentences.length <= 2, `en ${key} has ${enSentences.length} sentences (max 2)`)
  }

  // Responsive layout & 44px touch-target checks in app.css (phone 390, tablet 820/1180, desktop).
  const appCss = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  assert.match(appCss, /\.host-card-top\s*\{[^}]*flex-wrap:\s*wrap;/)
  assert.match(appCss, /\.pick-head-row\s*\{[^}]*flex-wrap:\s*wrap;/)
  assert.match(appCss, /\.host-caps-sec\s*\{[^}]*max-width:\s*100%;[^}]*min-width:\s*0;/)
  assert.match(appCss, /\.host-cap-chips\s*\{[^}]*flex-wrap:\s*wrap;/)
  // 44px finger targets on touch only; with a mouse the tab's buttons are a page button's height (1207).
  assert.match(appCss, /@media \(pointer: coarse\) \{\s*\.host-caps-recheck, \.host-caps-settings-btn, \.host-caps-herdr-btn, \.host-caps-sec \.corrald-btn \{ min-height: 44px; min-width: 44px; \}/)
  assert.doesNotMatch(appCss, /^\.host-caps-(recheck|settings-btn|herdr-btn) \{[^}]*min-height:\s*44px/m)
  assert.match(appCss, /^\.host-caps-sec \.corrald-btn \{[^}]*min-height: var\(--h-btn\);/m)
}

// 8. fix1 regressions (Items 5, 7, 8, 9, 10, 11, 12, 13):
{
  // Item 5: AccessTierBadge stops synthetic event bubbling on both trigger button
  // and portaled Dialog so tablet/desktop row click/dblclick never connects host.
  const badgeSrc = readFileSync(fileURLToPath(new URL('../src/components/AccessTierBadge.tsx', import.meta.url)), 'utf8')
  assert.match(badgeSrc, /className="access-tier-portal-stop"/)
  assert.match(badgeSrc, /onClick=\{stopPortalEvent\}/)
  assert.match(badgeSrc, /onDoubleClick=\{stopPortalEvent\}/)
  assert.match(badgeSrc, /onPointerDown=\{stopPortalEvent\}/)

  // Item 7 & 8: effective corrald running state excludes paused and admin_disabled,
  // and Terminal subscribes to live corrald updates.
  assert.equal(isCorraldEffectivelyRunning({ state: 'running', admin_disabled: false }), true)
  assert.equal(isCorraldEffectivelyRunning({ state: 'paused', admin_disabled: false }), false)
  assert.equal(isCorraldEffectivelyRunning({ state: 'running', admin_disabled: true }), false)
  assert.equal(isCorraldEffectivelyRunning({ state: 'off', admin_disabled: false }), false)
  assert.equal(isCorraldEffectivelyRunning(null), false)
  const termSrc = readFileSync(fileURLToPath(new URL('../src/pages/Terminal.tsx', import.meta.url)), 'utf8')
  assert.match(termSrc, /subscribeHostCorrald\(hostId/)
  assert.match(termSrc, /subscribeAdminCorraldPolicy\(/)
  assert.match(termSrc, /plainTerminalBannerModel\(info/)

  // Item 9: unknown or missing capabilities NEVER claim "not installed" or show install commands.
  for (const input of [
    { level: 'basic', auth: 'key', tmux: 'unknown', herdr: 'unknown' },
    { level: 'basic', auth: 'key', tmux: undefined, herdr: undefined },
    { level: 'basic', auth: 'key', tmux: 'missing', herdr: 'unknown' },
    { level: 'basic', auth: 'key', tmux: 'unknown', herdr: 'missing', isPlainSession: true },
    { level: 'standard', auth: 'key', tmux: 'installed', herdr: 'unknown', corrald_running: true },
    { level: 'standard', auth: 'key', tmux: 'installed', herdr: undefined, corrald_running: true },
  ]) {
    const items = tierMissingItems(input)
    assert.ok(items.some((i) => i.id === 'unchecked_caps' && i.action === 'check_host'), `expected unchecked_caps for ${JSON.stringify(input)}, got ${JSON.stringify(items)}`)
    assert.ok(!items.some((i) => i.action === 'install_herdr' || i.action === 'install_mux'), `must not suggest install for unknown caps: ${JSON.stringify(items)}`)
  }
  // Only explicit 'missing' suggests install.
  assert.deepEqual(
    tierMissingItems({ level: 'basic', auth: 'key', tmux: 'missing', herdr: 'missing' }).map((i) => i.action),
    ['install_mux'],
  )
  assert.deepEqual(
    tierMissingItems({ level: 'standard', auth: 'key', tmux: 'installed', herdr: 'missing', corrald_running: true }).map((i) => i.action),
    ['install_herdr'],
  )

  // Item 10: current session upgrade guidance follows actual open method.
  assert.deepEqual(
    tierMissingItems({
      level: 'standard',
      auth: 'key',
      tmux: 'installed',
      herdr: 'installed',
      corrald_running: true,
      sessionPersistence: 'tmux',
    }),
    [{ id: 'tmux_on_herdr_host', descKey: 'access.missing.tmuxOnHerdrHost', action: 'reopen_herdr' }],
  )
  assert.deepEqual(
    tierMissingItems({
      level: 'basic',
      auth: 'key',
      tmux: 'installed',
      herdr: 'installed',
      corrald_running: true,
      sessionPersistence: 'none',
      isPlainSession: true,
    }),
    [{ id: 'plain_session_herdr', descKey: 'access.missing.plainSessionHerdr', action: 'reopen_herdr' }],
  )
  assert.deepEqual(
    tierMissingItems({
      level: 'basic',
      auth: 'key',
      tmux: 'installed',
      herdr: 'missing',
      corrald_running: false,
      sessionPersistence: 'none',
      isPlainSession: true,
    }),
    [{ id: 'plain_session_mux', descKey: 'access.missing.plainSessionMux', action: 'reopen_mux' }],
  )

  // Item 12: plainTerminalBannerModel shares tierMissingItems judgment and copy.
  clearPlainHintMemory()
  const store = memoryStore()
  const fallbackSession = { host_id: 42, persistence: 'none', no_mux: true }
  const onHerdrHost = plainTerminalBannerModel(
    fallbackSession,
    { auth: 'key', tmux: 'installed', herdr: 'installed', corrald_running: true, globalMode: 'ask', hostMuted: false },
    store,
  )
  assert.equal(onHerdrHost.show, true)
  assert.deepEqual(onHerdrHost.item, {
    id: 'plain_session_herdr',
    descKey: 'access.missing.plainSessionHerdr',
    action: 'reopen_herdr',
  })
  const onNoMuxHost = plainTerminalBannerModel(
    fallbackSession,
    { auth: 'key', tmux: 'missing', herdr: 'missing', globalMode: 'ask', hostMuted: false },
    store,
  )
  assert.equal(onNoMuxHost.show, true)
  assert.deepEqual(onNoMuxHost.item, {
    id: 'no_mux',
    descKey: 'access.missing.noMux',
    action: 'install_mux',
  })
  const onUncheckedHost = plainTerminalBannerModel(
    fallbackSession,
    { auth: 'key', tmux: 'unknown', herdr: 'unknown', globalMode: 'ask', hostMuted: false },
    store,
  )
  assert.equal(onUncheckedHost.show, true)
  assert.deepEqual(onUncheckedHost.item, {
    id: 'unchecked_caps',
    descKey: 'access.missing.uncheckedCaps',
    action: 'check_host',
  })
  assert.equal(
    plainTerminalBannerModel(fallbackSession, { auth: 'key', tmux: 'missing', herdr: 'missing', globalMode: 'never' }, store).show,
    false,
  )

  // Item 13 + fix2 #3: verify FINAL effective CSS rules under pointer: coarse
  // in document cascade order (not just regex presence), so a later base rule
  // overriding min-width back to 32px fails immediately.
  function effectiveCoarseProps(cssText, targetSelector) {
    const clean = cssText.replace(/\/\*[\s\S]*?\*\//g, '')
    const props = {}
    const normSel = (s) => s.trim().replace(/\s+/g, ' ')
    const want = normSel(targetSelector)

    function walk(src, active) {
      let i = 0
      while (i < src.length) {
        while (i < src.length && /\s/.test(src[i])) i++
        if (i >= src.length) break
        const brace = src.indexOf('{', i)
        if (brace < 0) break
        const header = src.slice(i, brace).trim()
        // Find matching closing brace.
        let depth = 1
        let j = brace + 1
        while (j < src.length && depth > 0) {
          if (src[j] === '{') depth++
          else if (src[j] === '}') depth--
          j++
        }
        const body = src.slice(brace + 1, j - 1)
        i = j

        if (header.startsWith('@media')) {
          const cond = header.slice(6).trim()
          const appliesToCoarse =
            cond === '(pointer: coarse)' ||
            (cond.includes('pointer: coarse') && !cond.includes('pointer: fine') && !cond.includes('hover: hover'))
          if (active && appliesToCoarse) walk(body, true)
        } else if (header.startsWith('@')) {
          // Skip other at-rules (@keyframes, @supports, etc.).
        } else if (active) {
          const selectors = header.split(',').map(normSel)
          if (selectors.includes(want)) {
            for (const decl of body.split(';')) {
              const colon = decl.indexOf(':')
              if (colon < 0) continue
              const k = decl.slice(0, colon).trim().toLowerCase()
              const v = decl.slice(colon + 1).trim()
              if (k && v) props[k] = v
            }
          }
        }
      }
    }
    walk(clean, true)
    return props
  }
  const parsePx = (v) => {
    const m = /^(\d+(?:\.\d+)?)px$/.exec(v ?? '')
    return m ? Number(m[1]) : NaN
  }

  // Self-test: prove effectiveCoarseProps catches a later overriding rule.
  assert.equal(
    effectiveCoarseProps('@media (pointer: coarse) { .x { min-width: 44px; } } .x { min-width: 32px; }', '.x')['min-width'],
    '32px',
  )

  const appCss = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

  const copyProps = effectiveCoarseProps(appCss, '.access-tier-copy')
  assert.ok(parsePx(copyProps['min-width']) >= 44, `.access-tier-copy coarse min-width=${copyProps['min-width']} (< 44px)`)
  assert.ok(parsePx(copyProps['min-height']) >= 44, `.access-tier-copy coarse min-height=${copyProps['min-height']} (< 44px)`)

  const muteProps = effectiveCoarseProps(appCss, '.access-tier-mute')
  assert.ok(parsePx(muteProps['min-width']) >= 44, `.access-tier-mute coarse min-width=${muteProps['min-width']} (< 44px)`)
  assert.ok(parsePx(muteProps['min-height']) >= 44, `.access-tier-mute coarse min-height=${muteProps['min-height']} (< 44px)`)

  const pickMuteProps = effectiveCoarseProps(appCss, '.pick-herdr-suggest-acts .link-btn')
  assert.ok(parsePx(pickMuteProps['min-width']) >= 44, `.pick-herdr-suggest-acts .link-btn coarse min-width=${pickMuteProps['min-width']} (< 44px)`)
  assert.ok(parsePx(pickMuteProps['min-height']) >= 44, `.pick-herdr-suggest-acts .link-btn coarse min-height=${pickMuteProps['min-height']} (< 44px)`)

  const badgeAfterProps = effectiveCoarseProps(appCss, '.access-tier-badge::after')
  assert.equal(badgeAfterProps.width, 'max(100%, 44px)')
  assert.equal(badgeAfterProps.height, 'max(100%, 44px)')

  const termCopyProps = effectiveCoarseProps(termCss, '.term-plain-hint-copy')
  assert.ok(parsePx(termCopyProps['min-width']) >= 44 && parsePx(termCopyProps['min-height']) >= 44, `.term-plain-hint-copy coarse=${JSON.stringify(termCopyProps)}`)

  const termCloseProps = effectiveCoarseProps(termCss, '.term-plain-hint-close')
  assert.ok(parsePx(termCloseProps['min-width']) >= 44 && parsePx(termCloseProps['min-height']) >= 44, `.term-plain-hint-close coarse=${JSON.stringify(termCloseProps)}`)

  // Bilingual copy & <= 2 sentence checks for all newly added fix1 + fix2 i18n keys.
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
  const zhStart = i18nSrc.indexOf('const zh = {')
  const enStart = i18nSrc.indexOf('const en: Record<Key, string> = {')
  const zhBlock = i18nSrc.slice(zhStart, enStart)
  const enBlock = i18nSrc.slice(enStart)
  const readEntry = (block, key) => {
    const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    const m = new RegExp(`'${escaped}'\\s*:\\s*(['"])((?:\\\\.|(?!\\1).)*)\\1`).exec(block)
    return m ? m[2] : null
  }
  const newKeys = [
    'error.jump_credential_unreadable_named',
    'host.check.jump.credential_unreadable',
    'host.check.jump.editBtn',
    'access.missing.plainSessionHerdr',
    'access.missing.plainSessionMux',
    'access.missing.tmuxOnHerdrHost',
    'access.missing.uncheckedCaps',
    'access.missing.askUncheckedCaps',
    'access.act.checkHost',
    'access.act.reopenHerdr',
    'access.act.reopenInHerdr',
    'access.act.reopenMux',
  ]
  for (const key of newKeys) {
    assert.ok(readEntry(zhBlock, key), `missing zh key ${key}`)
    assert.ok(readEntry(enBlock, key), `missing en key ${key}`)
  }
  assert.equal(
    readEntry(zhBlock, 'access.missing.askUncheckedCaps'),
    '这台主机每次连接都要输入密码，无法在后台自动检查；可以先打开一个终端会话再重新检查，或改用密钥登录。',
  )
  for (const key of [
    'access.missing.plainSessionHerdr',
    'access.missing.plainSessionMux',
    'access.missing.tmuxOnHerdrHost',
    'access.missing.uncheckedCaps',
    'access.missing.askUncheckedCaps',
  ]) {
    const zhSentences = readEntry(zhBlock, key).split('。').filter((s) => s.trim().length > 0)
    assert.ok(zhSentences.length <= 2, `zh ${key} has ${zhSentences.length} sentences (max 2)`)
    const enSentences = readEntry(enBlock, key).split('.').filter((s) => s.trim().length > 0)
    assert.ok(enSentences.length <= 2, `en ${key} has ${enSentences.length} sentences (max 2)`)
  }
}

// 9. fix2 regressions (Item 1 stale sync race, Item 2 auth='ask' no check button):
{
  // fix2 #1: a GET that started BEFORE a local dismiss must NOT clear local
  // dismissal or flip muted back to false when its stale response arrives.
  clearPlainHintMemory()
  const store = memoryStore()
  const staleReqSeq = installHintSyncSeq()
  dismissPlainHintHost(77, store)
  assert.equal(isPlainHintDismissed(77, store), true)

  const staleResult = syncHostInstallHintMuted(77, false, staleReqSeq, store)
  assert.equal(staleResult, true, 'stale GET muted=false must not override newer local dismiss')
  assert.equal(isPlainHintDismissed(77, store), true, 'stale GET must not clear local dismissal')

  // A subsequent GET started AFTER the local dismiss DOES adopt server muted=false.
  const freshReqSeq = installHintSyncSeq()
  const freshResult = syncHostInstallHintMuted(77, false, freshReqSeq, store)
  assert.equal(freshResult, false, 'fresh GET started after local dismiss should adopt server muted=false')
  assert.equal(isPlainHintDismissed(77, store), false, 'fresh GET muted=false should clear local dismissal')

  // Reverse race: stale GET muted=true arriving after a local restore must not flip back to true.
  const staleMutedSeq = installHintSyncSeq()
  restorePlainHintHost(77, store)
  assert.equal(syncHostInstallHintMuted(77, true, staleMutedSeq, store), false)
  clearPlainHintMemory()

  // All four sync entry points pass a request sequence to syncHostInstallHintMuted.
  for (const rel of ['../src/pages/Hosts.tsx', '../src/pages/HostEdit.tsx', '../src/pages/OpenPicker.tsx', '../src/pages/Terminal.tsx']) {
    const src = readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
    assert.match(src, /syncHostInstallHintMuted\([^,]+,\s*[^,]+,\s*(?:hintSeq|syncSeq)\)/, `${rel} must pass sync sequence`)
  }

  // fix2 #2 + UX 043: auth='ask' hosts never show check_host; merged into a single ask card offering switch_to_key.
  for (const input of [
    { level: 'basic', auth: 'ask', tmux: 'unknown', herdr: 'unknown' },
    { level: 'basic', auth: 'ask', tmux: undefined, herdr: undefined },
    { level: 'basic', auth: 'ask', tmux: 'unknown', herdr: 'unknown', isPlainSession: true },
    { level: 'basic', auth: 'ask', tmux: undefined, herdr: undefined, sessionPersistence: 'none', isPlainSession: true },
  ]) {
    const items = tierMissingItems(input)
    assert.ok(!items.some((i) => i.action === 'check_host'), `auth='ask' must not offer check_host: ${JSON.stringify(items)}`)
    assert.deepEqual(items, [{ id: 'ask', descKey: 'access.missing.askAuth', action: 'switch_to_key' }])
  }
  const askBanner = plainTerminalBannerModel(
    { host_id: 88, persistence: 'none', no_mux: true },
    { auth: 'ask', tmux: 'unknown', herdr: 'unknown', globalMode: 'ask', hostMuted: false },
    store,
  )
  assert.equal(askBanner.show, true)
  assert.deepEqual(askBanner.item, {
    id: 'ask',
    descKey: 'access.missing.askAuth',
    action: 'switch_to_key',
  })

  // HostEdit supports ?switchKey=1 and AccessTierBadge hides check_host for auth='ask'.
  const hostEditSrc = readFileSync(fileURLToPath(new URL('../src/pages/HostEdit.tsx', import.meta.url)), 'utf8')
  assert.match(hostEditSrc, /params\.get\('switchKey'\)\s*===\s*'1'/)
  assert.match(hostEditSrc, /onSwitchToKey=\{openSwitchToKey\}/)
  const badgeSrc = readFileSync(fileURLToPath(new URL('../src/components/AccessTierBadge.tsx', import.meta.url)), 'utf8')
  assert.match(badgeSrc, /item\.action === 'check_host' && ctx\.auth !== 'ask'/)
  assert.match(badgeSrc, /item\.action === 'switch_to_key'/)
}

console.log('access-hint: all tests passed')
