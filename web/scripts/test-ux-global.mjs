import assert from 'node:assert/strict'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const webRoot = fileURLToPath(new URL('..', import.meta.url))
const readSrc = (rel) => readFileSync(join(webRoot, 'src', rel), 'utf8')

if (typeof globalThis.navigator === 'undefined') {
  globalThis.navigator = { language: 'en', platform: 'Linux' }
}

async function loadTsModule(rel, replacements = []) {
  let src = readSrc(rel)
  for (const [pat, rep] of replacements) src = src.replace(pat, rep)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const i18nMod = await loadTsModule('i18n.ts')
const sideStateUrl = `data:text/javascript;base64,${Buffer.from(
  ts.transpileModule(readSrc('terminal/sideState.ts'), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText,
).toString('base64')}`
const paletteLogic = await loadTsModule('paletteLogic.ts', [
  [/from\s+['"]\.\/terminal\/sideState['"]/, `from '${sideStateUrl}'`],
])
const costMod = await loadTsModule('terminal/costFormat.ts')
const askData = JSON.parse(readSrc('terminal/askTextData.json'))
const askMod = await loadTsModule('terminal/askText.ts', [
  ["import { getLang, t } from '../i18n'", "let _lang = 'en'; export const __setLang = (l) => { _lang = l }; const getLang = () => _lang; const t = (k) => k;"],
  ["import askTextData from './askTextData.json'", `const askTextData = ${JSON.stringify(askData)};`],
])
const pageTextMod = await loadTsModule('pages/pageText.ts', [
  [
    "import { formatList, getLang, hasKey, relTime, t, type I18nKey } from '../i18n'",
    "const formatList = (xs) => xs.join(', '); const getLang = () => 'en'; const hasKey = () => false; const relTime = () => ''; const t = (k) => k;",
  ],
  ["import type { HostCapabilities, HostDiagnostics } from '../api'", ''],
])

const i18nRaw = readSrc('i18n.ts')
const appCss = readSrc('styles/app.css')
const termCss = readSrc('styles/terminal.css')
const workbenchTsx = readSrc('workbench.tsx')
const appTsx = readSrc('app.tsx')
const uiTsx = readSrc('components/ui.tsx')
const filesDialogTsx = readSrc('terminal/FilesDialog.tsx')
const paletteTsx = readSrc('palette.tsx')
const agentsChatTsx = readSrc('pages/AgentsChat.tsx')
const convoTsx = readSrc('terminal/Conversation.tsx')
const settingsTsx = readSrc('pages/Settings.tsx')
const adminSysTsx = readSrc('pages/AdminSystemSettings.tsx')
const hostsTsx = readSrc('pages/Hosts.tsx')
const openPickerTsx = readSrc('pages/OpenPicker.tsx')
const sessionCardTsx = readSrc('terminal/sessionCard.tsx')

function parseI18nTables(raw) {
  const zh = new Map()
  const en = new Map()
  let mode = null
  for (const l of raw.split('\n')) {
    if (/^const zh\s*=/.test(l)) mode = 'zh'
    else if (/^const en\s*[:=]/.test(l)) mode = 'en'
    else if (/^\}\s*$/.test(l)) mode = null
    const m = /^\s*'([^']+)':\s*(['"])(.*)\2,?\s*$/.exec(l)
    if (m && mode) (mode === 'zh' ? zh : en).set(m[1], m[3])
  }
  return { zh, en }
}

const { zh, en } = parseI18nTables(i18nRaw)

// ============================================================================
// 026: Unified "Needs you" / "等你处理" naming + specific card labels
// ============================================================================
{
  for (const key of ['agents.onlyMine', 'palette.waiting', 'convo.status.blocked', 'convo.live.ask', 'convo.group.todo', 'agentTabs.status.blocked']) {
    assert.equal(zh.get(key), '等你处理', `zh ${key} should be 等你处理`)
    assert.equal(en.get(key), 'Needs you', `en ${key} should be Needs you`)
  }
  assert.equal(zh.get('agents.onlyMineCount'), '等你处理 {n}')
  assert.equal(en.get('agents.onlyMineCount'), 'Needs you {n}')
  assert.equal(zh.get('nav.waitingN'), '{n} 个等你处理')
  assert.equal(en.get('nav.waitingN'), '{n} need you')
  assert.equal(zh.get('wb.waitingN'), '{n} 个等你处理')
  assert.equal(en.get('wb.waitingN'), '{n} need you')
  assert.equal(zh.get('herdr.waiting'), '{n} 个智能体等你处理')
  assert.equal(zh.get('hosts.herdrWaiting'), '{n} 个智能体等你处理')
  assert.equal(zh.get('convo.waitApprove'), '等你批准：{s}')
  assert.equal(en.get('convo.waitApprove'), 'Awaiting approval: {s}')
  assert.equal(zh.get('convo.waitAnswer'), '等你回答：{s}')
  assert.equal(en.get('convo.waitAnswer'), 'Awaiting your answer: {s}')
  assert.equal(askData.waitKinds.waiting.zh, '等你处理')
  assert.equal(askData.waitKinds.waiting.en, 'Needs you')
}

// ============================================================================
// 029: Avoid exposing internal jargon and mechanics
// ============================================================================
{
  assert.doesNotMatch(zh.get('access.missing.noCorrald') ?? '', /SSH 轮询/)
  assert.match(zh.get('access.missing.noCorrald') ?? '', /慢一些/)
  assert.doesNotMatch(zh.get('agents.closeBody') ?? '', /herdr 窗格/)
  assert.doesNotMatch(zh.get('agents.closeBodyWorking') ?? '', /herdr 窗格/)
  assert.match(zh.get('newAgent.worktree') ?? '', /git worktree/)
  assert.doesNotMatch(zh.get('newAgent.worktree') ?? '', /工作副本/)
  assert.equal(zh.get('newAgent.closedOnly'), '仅显示已结束')
  assert.equal(zh.get('admin.sysSettings.status.corrald'), '辅助进程')
  assert.doesNotMatch(zh.get('herdrInstall.doneBody') ?? '', /体验级别/)
  assert.match(zh.get('herdrInstall.doneBody') ?? '', /可用功能/)
  for (const [k, v] of zh) assert.equal(v.includes('Herdr'), false, `zh ${k} must use lowercase herdr`)
  for (const [k, v] of en) assert.equal(v.includes('Herdr'), false, `en ${k} must use lowercase herdr`)
}

// ============================================================================
// 030 & terms.md: Global terminology unification
// ============================================================================
{
  const forbiddenZh = ['子代理', '待处理', '等你回复', '账号', '凭据', '思考翻译', '我自己的连接', '个人辅助模型', '对话视图', '立即发送', '体验级别', '标准体验']
  for (const term of forbiddenZh) {
    for (const [k, v] of zh) {
      if (term === '待处理' && (k.startsWith('inbox.') || k === 'nav.inboxPendingN')) continue
      assert.equal(v.includes(term), false, `zh ${k} still contains old term "${term}": ${v}`)
    }
  }
  for (const [k, v] of zh) {
    if (v.includes('代理')) {
      assert.match(v, /反向代理|网络代理|系统代理|代理头|信任代理/, `zh ${k} uses bare 代理: ${v}`)
    }
  }
  for (const [k, v] of en) {
    assert.doesNotMatch(v, /sub-agent/i, `en ${k} still uses hyphenated sub-agent: ${v}`)
    assert.doesNotMatch(v, /\bFor you\b/, `en ${k} still uses "For you": ${v}`)
    assert.doesNotMatch(v, /\buser name\b/i, `en ${k} still uses "user name": ${v}`)
  }
  // Settings Terminal Advanced subpage heading matches breadcrumb
  assert.match(settingsTsx, /case 'terminal':[\s\S]*if \(sub === 'advanced'\)[\s\S]*<h2>\{t\('settings\.sub\.advanced'\)\}<\/h2>/)
}

// ============================================================================
// 031: Unambiguous labels and buttons
// ============================================================================
{
  assert.equal(zh.get('hosts.lastConnected'), '{when}连接过')
  assert.equal(zh.get('reply.enter'), '发送回车')
  assert.equal(en.get('reply.enter'), 'Send Enter')
  assert.equal(zh.get('reply.esc'), '发送 Esc')
  assert.equal(en.get('reply.esc'), 'Send Esc')
  assert.equal(zh.get('settings.speech.savePrefs'), '保存术语')
  assert.equal(en.get('settings.speech.savePrefs'), 'Save terms')
  assert.match(settingsTsx, /toast\(t\('settings\.speech\.langSaved'\)\)/)
  assert.match(settingsTsx, /chat:\s*`\$\{t\('settings\.status\.groupBy', \{ by: groupText \}\)\} · \$\{translateText\}`/)
  assert.match(openPickerTsx, /const isNamedDefault = s\.default && !s\.display_name && \(!s\.name \|\| s\.name\.toLowerCase\(\) === 'default'\)/)
}

// ============================================================================
// 100: No CJK full-width punctuation leaked into English concatenation
// ============================================================================
{
  assert.equal(i18nMod.formatList(['a', 'b', 'c'], 'zh-CN'), 'a、b、c')
  assert.equal(i18nMod.formatList(['a', 'b', 'c'], 'en'), 'a, b, c')
  assert.equal(i18nMod.joinLabel('More', 'tmux-box', 'en'), 'More: tmux-box')
  assert.equal(i18nMod.joinLabel('更多', 'tmux-box', 'zh-CN'), '更多：tmux-box')
  assert.equal(i18nMod.joinClause('tmux-box', 'Switch session', 'en'), 'tmux-box, Switch session')
  assert.equal(i18nMod.joinClause('tmux-box', '切换会话', 'zh-CN'), 'tmux-box，切换会话')
  assert.equal(i18nMod.formatParen('Alice', 'alice', 'en'), 'Alice (alice)')
  assert.equal(i18nMod.formatParen('Alice', 'alice', 'zh-CN'), 'Alice（alice）')

  const srcFiles = []
  const walk = (d) => {
    for (const n of readdirSync(d)) {
      const p = join(d, n)
      if (statSync(p).isDirectory()) walk(p)
      else if (/\.(ts|tsx)$/.test(n) && n !== 'i18n.ts' && n !== 'pageText.ts') srcFiles.push(p)
    }
  }
  walk(join(webRoot, 'src'))
  for (const f of srcFiles) {
    const content = readFileSync(f, 'utf8')
    assert.doesNotMatch(content, /\.join\('、'\)/, `${relative(webRoot, f)} must use formatList instead of .join('、')`)
    assert.doesNotMatch(content, /aria-label=\{`[^`]*[：，][^`]*`\}/, `${relative(webRoot, f)} must use joinLabel/joinClause in aria-label`)
  }
}

// ============================================================================
// 101: Idiomatic English copy, touch "(esc)" stripping, separate username error
// ============================================================================
{
  assert.doesNotMatch(en.get('error.cannot_verify') ?? '', /cannot be told/i)
  assert.doesNotMatch(en.get('tabs.closeConfirm') ?? '', /hung up on/i)
  assert.match(en.get('convo.askRule') ?? '', /^Will be saved as a rule/)
  assert.notEqual(en.get('term.composerPlaceholder'), 'Type a message to send')

  // Touch strips trailing "(esc)" in English mode, desktop keeps it
  askMod.__setLang('en')
  assert.equal(
    askMod.choiceText('No, and tell Codex what to do differently (esc)', { touch: true }).text,
    'No, and tell Codex what to do differently',
  )
  assert.equal(
    askMod.choiceText('No, and tell Codex what to do differently (esc)', { touch: false }).text,
    'No, and tell Codex what to do differently (esc)',
  )

  // Empty username vs username with spaces produce distinct error keys
  const emptyErr = pageTextMod.hostFormErrors({ name: 'a', address: '10.0.0.1', port: '22', username: '', auth: 'ask', credentialId: null })
  assert.deepEqual(emptyErr, [['username', 'hostField.usernameEmpty']])
  const spaceErr = pageTextMod.hostFormErrors({ name: 'a', address: '10.0.0.1', port: '22', username: 'a b', auth: 'ask', credentialId: null })
  assert.deepEqual(spaceErr, [['username', 'hostField.username']])
}

// ============================================================================
// 103: Consistent locale-aware time formatting
// ============================================================================
{
  const sampleMs = Date.UTC(2026, 10, 18, 8, 51, 5)
  const zhDt = i18nMod.formatDateTime(sampleMs, 'zh-CN')
  const enDt = i18nMod.formatDateTime(sampleMs, 'en')
  assert.match(zhDt, /2026年11月18日/)
  assert.match(enDt, /Nov 18, 2026/)
  assert.match(i18nMod.formatShortDate(sampleMs, 'zh-CN', Date.UTC(2026, 11, 5)), /11月18日/)
  assert.match(i18nMod.formatShortDate(sampleMs, 'en', Date.UTC(2026, 11, 5)), /Nov 18/)

  // relTime > 7 days formats as localized short date instead of "42 days ago"
  i18nMod.setLang('en')
  const nowMs = Date.UTC(2026, 11, 5, 12, 0, 0)
  const tenDaysAgoUnix = Math.floor((nowMs - 10 * 86400 * 1000) / 1000)
  const threeDaysAgoUnix = Math.floor((nowMs - 3 * 86400 * 1000) / 1000)
  assert.equal(i18nMod.relTime(threeDaysAgoUnix, nowMs), '3 d ago')
  assert.match(i18nMod.relTime(tenDaysAgoUnix, nowMs), /Nov 25/)

  // Ensure no bare toLocaleString()/toLocaleTimeString()/toLocaleDateString([]) remain
  const srcFiles = []
  const walk = (d) => {
    for (const n of readdirSync(d)) {
      const p = join(d, n)
      if (statSync(p).isDirectory()) walk(p)
      else if (/\.(ts|tsx)$/.test(n)) srcFiles.push(p)
    }
  }
  walk(join(webRoot, 'src'))
  for (const f of srcFiles) {
    const content = readFileSync(f, 'utf8')
    assert.doesNotMatch(content, /\.toLocaleString\(\)/, `${relative(webRoot, f)} has bare toLocaleString()`)
    assert.doesNotMatch(content, /\.toLocaleTimeString\(\)/, `${relative(webRoot, f)} has bare toLocaleTimeString()`)
    assert.doesNotMatch(content, /\.toLocaleDateString\(\[\]/, `${relative(webRoot, f)} has browser-default toLocaleDateString([])`)
  }
}

// ============================================================================
// 104: Punctuation, untranslated labels, i18n units, English spelling/casing
// ============================================================================
{
  assert.equal(zh.get('convo.fleet.stopAll'), '停止全部运行中子智能体（{n}）')
  assert.equal(zh.get('convo.side.shortcuts'), '键盘快捷键（?）')
  assert.equal(zh.get('macro.textStep'), '文字「{text}」')
  assert.equal(zh.get('convo.mode.build'), '构建模式')
  assert.equal(en.get('admin.sysSettings.range.language'), 'Options: Follow browser, Simplified Chinese, or English')
  for (const [k, v] of zh) assert.equal(/[“”]/.test(v), false, `zh ${k} must use 「」 instead of “”`)
  for (const [k, v] of en) {
    assert.doesNotMatch(v, /\bcancelled\b/i, `en ${k} should use American spelling canceled`)
    if (!/^https?:\/\//.test(v)) {
      assert.doesNotMatch(v, /(?<!\/)\bwebhooks?\b/, `en ${k} should capitalize Webhook`)
    }
  }
  assert.deepEqual(
    costMod.formatDevinCostParts({ credits: 350 }, 'zh-CN', { credits: (n) => `${n} 积分` }),
    { acu: undefined, credits: '350 积分', summary: '350 积分' },
  )
  assert.doesNotMatch(sessionCardTsx, /tokens\(data\.ctx\.used\)\} tokens/)
}

// ============================================================================
// 069: Command palette shortcut on Windows/Linux + non-Mac palette icon (not the magnifier, which list search uses)
// ============================================================================
{
  const ev = (o) => ({ key: 'k', metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, isComposing: false, keyCode: 75, ...o })
  assert.equal(paletteLogic.isPaletteShortcut(ev({ metaKey: true }), true), true)
  assert.equal(paletteLogic.isPaletteShortcut(ev({ ctrlKey: true, shiftKey: true }), true), false)
  assert.equal(paletteLogic.isPaletteShortcut(ev({ ctrlKey: true, shiftKey: true }), false), true)
  assert.equal(paletteLogic.isPaletteShortcut(ev({ ctrlKey: true }), false), false, 'bare Ctrl+K must not hijack browser/terminal on Windows/Linux')
  assert.equal(paletteLogic.isPaletteShortcut(ev({ ctrlKey: true, shiftKey: true, isComposing: true }), false), false)
  assert.equal(paletteLogic.paletteShortcutLabel(true), '⌘K')
  assert.equal(paletteLogic.paletteShortcutLabel(false), 'Ctrl+Shift+K')
  assert.equal(paletteLogic.paletteAriaKeyshortcuts(true), 'Meta+K')
  assert.equal(paletteLogic.paletteAriaKeyshortcuts(false), 'Control+Shift+K')

  assert.match(paletteTsx, /isPaletteShortcut\(e, PALETTE_IS_MAC\)/)
  assert.match(workbenchTsx, /PALETTE_IS_MAC \? <Command\b[^>]*\/> : <SquareSlash\b[^>]*\/>/)
  assert.doesNotMatch(workbenchTsx, /PALETTE_IS_MAC \? <Command\b[^>]*\/> : <Search\b/, 'palette must not reuse the list-search magnifier')
  assert.match(workbenchTsx, /aria-keyshortcuts=\{PALETTE_ARIA_KEY\}/)
  assert.match(agentsChatTsx, /agents-phone-palette-btn[\s\S]*?<SquareSlash\b/)
  assert.match(convoTsx, /\[\[PALETTE_KEY\], 'settings\.general\.scPalette'\]/)
  assert.match(settingsTsx, /isMac \? '⌘K' : 'Ctrl\+Shift\+K'/)
}

// ============================================================================
// 063: Confirm dialog pending state + live region
// ============================================================================
{
  assert.match(uiTsx, /busyLabel\?: string/)
  assert.match(uiTsx, /aria-busy=\{busy \|\| undefined\}/)
  assert.match(uiTsx, /role="status" aria-live="polite"/)
  assert.match(uiTsx, /\{busy \? busyText : props\.confirm\}/)
  assert.match(filesDialogTsx, /busyLabel=\{t\('common\.deleting'\)\}/)
}

// ============================================================================
// 094: Skip to main content link before sidebar/rail
// ============================================================================
{
  assert.match(workbenchTsx, /export function SkipToMain/)
  assert.match(appTsx, /<SkipToMain targetId="main-content" \/>[\s\S]*<Rail active=\{active\} \/>[\s\S]*id="main-content" tabIndex=\{-1\}/)
  assert.match(appCss, /\.skip-link\s*\{[\s\S]*min-height:\s*44px;/)
  assert.match(appCss, /\.skip-link:focus/)
}

// ============================================================================
// 095: rem font size scale respecting browser font size
// ============================================================================
{
  for (const v of ['--fs-note', '--fs-sub', '--fs-ui', '--fs-body', '--fs-h3', '--fs-head', '--fs-title', '--fs-body-touch', '--fs-h3-touch']) {
    assert.match(appCss, new RegExp(`${v}:\\s*[0-9.]+rem;`), `${v} must use rem`)
  }
  assert.match(appCss, /--fs-input-touch:\s*max\(16px,\s*1rem\);/)
}

// ============================================================================
// 096: prefers-reduced-motion covers JS smooth scroll and gentle loading pulse
// ============================================================================
{
  for (const [name, src] of [
    ['Settings.tsx', settingsTsx],
    ['AdminSystemSettings.tsx', adminSysTsx],
    ['Hosts.tsx', hostsTsx],
  ]) {
    assert.doesNotMatch(src, /behavior:\s*'smooth'/, `${name} must guard smooth scroll with prefers-reduced-motion`)
  }
  assert.match(appCss, /@keyframes reduced-pulse/)
  assert.match(termCss, /@media \(prefers-reduced-motion: reduce\)[\s\S]*reduced-pulse/)
}

// ============================================================================
// 097: WCAG AA contrast (>= 4.5) for locked admin rows and blocked timestamps
// ============================================================================
{
  assert.doesNotMatch(appCss, /\.admin-sys-item\.is-locked\s*\{\s*opacity:\s*0\.92/)
  assert.doesNotMatch(appCss, /\.admin-sys-list\s*>\s*\.setting\.is-locked\s*\{\s*opacity:\s*0\.92/)

  const lum = (hex) => {
    const [r, g, b] = hex
      .replace('#', '')
      .match(/../g)
      .map((x) => parseInt(x, 16) / 255)
      .map((c) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4))
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  const cr = (a, b) => {
    const l1 = lum(a)
    const l2 = lum(b)
    return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05)
  }
  const mix = (hex1, hex2, p) => {
    const c1 = hex1.replace('#', '').match(/../g).map((x) => parseInt(x, 16))
    const c2 = hex2.replace('#', '').match(/../g).map((x) => parseInt(x, 16))
    return '#' + c1.map((v, i) => Math.round(v * p + c2[i] * (1 - p)).toString(16).padStart(2, '0')).join('')
  }

  const lightWarnMatch = /\.term-root\.light,\s*\.term-vars\.light\s*\{[\s\S]*?--term-warn-text:\s*(#[0-9a-fA-F]{6})/.exec(termCss)
  assert.ok(lightWarnMatch, 'light --term-warn-text must be defined')
  const lightWarn = lightWarnMatch[1]
  // Check contrast against plain bg, chrome bg, selected row bg, and 10% amber-tinted blocked row bg
  assert.ok(cr(lightWarn, '#ffffff') >= 4.5, `light --term-warn-text on #ffffff < 4.5`)
  assert.ok(cr(lightWarn, '#f6f7f9') >= 4.5, `light --term-warn-text on #f6f7f9 < 4.5`)
  assert.ok(cr(lightWarn, '#edf0f4') >= 4.5, `light --term-warn-text on #edf0f4 < 4.5`)
  assert.ok(cr(lightWarn, mix(lightWarn, '#f6f7f9', 0.1)) >= 4.5, `light --term-warn-text on tinted blocked row < 4.5`)
}

// ============================================================================
// 098: Sticky dialog action bar for 200% zoom / short viewports
// ============================================================================
{
  assert.match(
    appCss,
    /\.dialog:not\(\.dlg\):not\(\.files-dialog\) > \.dialog-actions:last-child,[\s\S]*position:\s*sticky;[\s\S]*bottom:\s*0;/,
  )
}

console.log('ux global tests (all 15 items): ok')
