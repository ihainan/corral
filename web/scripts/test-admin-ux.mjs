import assert from 'node:assert/strict'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { checkSegFlexRules } from './seg-style-guard.mjs'

function loadTs(relPath, extraImports = {}) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Stub localStorage / window / document for i18n.ts in Node.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const settingsNavUrl = loadTs('../src/pages/settingsNav.ts', { '../i18n': i18nUrl })
const settingsNav = await import(settingsNavUrl)

// 1. Admin group visibility: visible only to admins; exact 3 links with correct hrefs.
{
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('settings.group.admin'), '管理')

  const memberNav = settingsNav.filterSettingsNav({ query: '', isAdmin: false, hasRecordings: false })
  assert.equal(memberNav.groups.some((g) => g.id === 'admin'), false, 'non-admin must not see Administration group')
  assert.equal(memberNav.links.length, 0, 'non-admin without recordings has no page links')

  const memberSearch = settingsNav.filterSettingsNav({ query: '系统设置', isAdmin: false, hasRecordings: false })
  assert.equal(memberSearch.links.length, 0, 'non-admin search must not reveal admin links')
  assert.equal(memberSearch.cats.some((c) => c.id === 'sysconf'), false, 'non-admin search must not reveal sysconf category')
  assert.equal(memberSearch.items.some((it) => it.cat === 'sysconf'), false, 'non-admin search must not reveal system setting items')

  const memberRecNav = settingsNav.filterSettingsNav({ query: '', isAdmin: false, hasRecordings: true })
  assert.equal(memberRecNav.groups.some((g) => g.id === 'admin'), false, 'non-admin with recordings still has no Administration group')
  assert.deepEqual(
    memberRecNav.links.map((l) => ({ id: l.id, group: l.group, href: l.href })),
    [{ id: 'recordings', group: 'terminal', href: '/recordings' }],
    'recordings link appears under Terminal when enabled',
  )

  const adminNav = settingsNav.filterSettingsNav({ query: '', isAdmin: true, hasRecordings: false })
  const adminGroup = adminNav.groups.find((g) => g.id === 'admin')
  assert.ok(adminGroup, 'admin must see Administration group')
  assert.equal(adminGroup.labelKey, 'settings.group.admin')
  assert.deepEqual(
    adminGroup.links.map((l) => ({ id: l.id, href: l.href, iconKey: l.iconKey })),
    [
      { id: 'users', href: '/admin/users', iconKey: 'users' },
      { id: 'audit', href: '/admin/audit', iconKey: 'scroll' },
    ],
    'admin group exposes Users and Audit log as external page links',
  )
  assert.deepEqual(
    adminGroup.cats.map((c) => ({ id: c.id, iconKey: c.iconKey })),
    [{ id: 'sysconf', iconKey: 'serverCog' }],
    'admin group exposes System settings as an inline Settings category',
  )

  // zh-CN search finds each admin entry and the group itself.
  assert.ok(
    settingsNav.filterSettingsNav({ query: '用户', isAdmin: true, hasRecordings: false }).links.some((l) => l.href === '/admin/users'),
    'zh-CN search finds Users',
  )
  assert.ok(
    settingsNav.filterSettingsNav({ query: '审计日志', isAdmin: true, hasRecordings: false }).links.some((l) => l.href === '/admin/audit'),
    'zh-CN search finds Audit log',
  )
  assert.ok(
    settingsNav.filterSettingsNav({ query: '系统设置', isAdmin: true, hasRecordings: false }).cats.some((c) => c.id === 'sysconf'),
    'zh-CN search finds System settings category',
  )
  assert.equal(
    settingsNav.filterSettingsNav({ query: '管理', isAdmin: true, hasRecordings: false }).links.length +
      settingsNav.filterSettingsNav({ query: '管理', isAdmin: true, hasRecordings: false }).cats.filter((c) => c.group === 'admin').length,
    3,
    'zh-CN search for 管理 matches all 3 admin entries (2 links + sysconf category)',
  )

  // en copy & search.
  i18n.setLang('en')
  assert.equal(i18n.t('settings.group.admin'), 'Administration')
  assert.ok(
    settingsNav.filterSettingsNav({ query: 'users', isAdmin: true, hasRecordings: false }).links.some((l) => l.href === '/admin/users'),
    'en search finds Users',
  )
  assert.ok(
    settingsNav.filterSettingsNav({ query: 'audit', isAdmin: true, hasRecordings: false }).links.some((l) => l.href === '/admin/audit'),
    'en search finds Audit log',
  )
  assert.ok(
    settingsNav.filterSettingsNav({ query: 'system settings', isAdmin: true, hasRecordings: false }).cats.some((c) => c.id === 'sysconf'),
    'en search finds System settings category',
  )
  assert.equal(
    settingsNav.filterSettingsNav({ query: 'administration', isAdmin: true, hasRecordings: false }).links.length +
      settingsNav.filterSettingsNav({ query: 'administration', isAdmin: true, hasRecordings: false }).cats.filter((c) => c.group === 'admin').length,
    3,
    'en search for Administration matches all 3 admin entries (2 links + sysconf category)',
  )
  assert.ok(
    settingsNav.filterSettingsNav({ query: 'recordings', isAdmin: false, hasRecordings: true }).links.some((l) => l.href === '/recordings'),
    'en search finds Recordings when enabled',
  )
}

// 1b. Full-page /settings (phone & touch tablet) sections: Administration + optional More (Recordings).
{
  assert.deepEqual(
    settingsNav.fullPageSettingsSections({ isAdmin: false, hasRecordings: false }),
    [],
    'non-admin without recordings has no top admin/more sections on full-page Settings',
  )

  const memberWithRec = settingsNav.fullPageSettingsSections({ isAdmin: false, hasRecordings: true })
  assert.deepEqual(
    memberWithRec.map((s) => ({ id: s.id, labelKey: s.labelKey, hrefs: s.links.map((l) => l.href) })),
    [{ id: 'more', labelKey: 'settings.more', hrefs: ['/recordings'] }],
    'non-admin with recordings sees only More -> Recordings on full-page Settings',
  )

  const adminOnly = settingsNav.fullPageSettingsSections({ isAdmin: true, hasRecordings: false })
  assert.deepEqual(
    adminOnly.map((s) => ({
      id: s.id,
      labelKey: s.labelKey,
      links: s.links.map((l) => ({ href: l.href, iconKey: l.iconKey })),
      cats: s.cats.map((c) => ({ id: c.id, iconKey: c.iconKey })),
    })),
    [
      {
        id: 'admin',
        labelKey: 'settings.group.admin',
        links: [
          { href: '/admin/users', iconKey: 'users' },
          { href: '/admin/audit', iconKey: 'scroll' },
        ],
        cats: [{ id: 'sysconf', iconKey: 'serverCog' }],
      },
    ],
    'admin without recordings sees Administration section with Users/Audit links and System settings category',
  )

  const adminWithRec = settingsNav.fullPageSettingsSections({ isAdmin: true, hasRecordings: true })
  assert.deepEqual(
    adminWithRec.map((s) => ({
      id: s.id,
      labelKey: s.labelKey,
      hrefs: s.links.map((l) => l.href),
      cats: s.cats.map((c) => c.id),
    })),
    [
      { id: 'admin', labelKey: 'settings.group.admin', hrefs: ['/admin/users', '/admin/audit'], cats: ['sysconf'] },
      { id: 'more', labelKey: 'settings.more', hrefs: ['/recordings'], cats: [] },
    ],
    'admin with recordings sees Administration and More (Recordings) sections on full-page Settings',
  )
}

// 2. Rail/sidebar omit admin icons (admins & members share the same rail); Settings highlights on /admin/* and AdminBack returns to Settings.
{
  const workbenchSrc = readFileSync(fileURLToPath(new URL('../src/workbench.tsx', import.meta.url)), 'utf8')
  const appSrc = readFileSync(fileURLToPath(new URL('../src/app.tsx', import.meta.url)), 'utf8')
  const adminSrc = readFileSync(fileURLToPath(new URL('../src/pages/Admin.tsx', import.meta.url)), 'utf8')
  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')

  assert.equal(workbenchSrc.includes("'/admin/users'") || workbenchSrc.includes("'/admin/audit'") || workbenchSrc.includes("'/admin/settings'"), false, 'left icon rail omits admin routes')
  assert.match(workbenchSrc, /export type RailKey = 'agents' \| 'inbox' \| 'terminals' \| 'hosts' \| 'keys' \| 'settings' \| 'recordings'/, 'RailKey drops admin-only keys')
  assert.equal(workbenchSrc.includes("key: 'users'") || workbenchSrc.includes("key: 'audit'") || workbenchSrc.includes("key: 'sysconf'"), false, 'Rail items omit admin keys')
  assert.equal(workbenchSrc.includes('SlidersHorizontal') || workbenchSrc.includes('ServerCog') || workbenchSrc.includes('ScrollText'), false, 'workbench rail drops unused admin icons')
  assert.match(workbenchSrc, /path === '\/admin' \|\| path\.startsWith\('\/admin\/'\)/, 'left icon rail highlights Settings on any /admin/* page')

  assert.equal(appSrc.includes("key: 'users'") || appSrc.includes("key: 'audit'") || appSrc.includes("key: 'sysconf'"), false, 'Shell sidebar omits admin nav items')
  assert.equal(appSrc.includes('SlidersHorizontal') || appSrc.includes('ServerCog') || appSrc.includes('ScrollText'), false, 'app Shell drops unused admin icons')
  assert.match(appSrc, /export function AdminBack\b[\s\S]*?openSettingsModal\('sysconf'\)/, 'AdminBack returns to Settings Administration section on desktop/tablet and /settings on phone')
  assert.match(adminSrc, /<AdminBack\b/, 'AdminUsersPage and AdminAuditPage wire AdminBack')
  assert.equal(adminSrc.includes('<PhoneBack'), false, 'AdminUsersPage and AdminAuditPage use AdminBack instead of phone-only PhoneBack')
  assert.equal(i18nSrc.includes("'nav.admin':"), false, 'dead nav.admin i18n key removed')
  assert.equal(i18nSrc.match(/'admin\.backToSettings':/g)?.length, 2, 'admin.backToSettings present in zh and en')

  assert.match(settingsSrc, /case 'serverCog':\s*return <ServerCog\b/, 'Settings maps serverCog to ServerCog for both modal and full-page views')
  assert.match(settingsSrc, /case 'sliders':\s*return <SlidersHorizontal\b/, 'Settings modal General keeps SlidersHorizontal (distinct from ServerCog)')

  // Full-page SettingsPage renders admin/more sections ONLY after the desktop early return,
  // and does NOT hide them with phone-only so touch tablets (820/1180) display them too.
  const desktopReturnIdx = settingsSrc.indexOf('if (desktop) {')
  const pageSectionsIdx = settingsSrc.indexOf('const pageSections = fullPageSettingsSections(')
  assert.ok(desktopReturnIdx > 0 && pageSectionsIdx > desktopReturnIdx, 'fullPageSettingsSections is rendered only in full-page Settings (never duplicated in desktop SettingsWorkbench)')
  assert.match(
    settingsSrc,
    /<section key=\{sec\.id\} className="section" data-settings-section=\{sec\.id\}>[\s\S]*?renderSettingsIcon\(link\.iconKey/,
    'full-page Settings renders admin/more section without phone-only and reuses shared ServerCog icon renderer',
  )

  // Clicking a link item in SettingsWorkbench closes the dialog on plain primary click (guarded when dirty).
  assert.match(settingsSrc, /const handleSelectExternalLink[\s\S]*?if \(!isPlainPrimaryClick\(e\)\) return[\s\S]*?onClose\?\.\(\)/, 'clicking admin nav link closes Settings modal')
}

// 3. Responsive CSS & touch targets >= 44px & .seg width: auto fixes.
{
  const css = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  assert.ok(css.includes('.seg { display: inline-flex; padding: 2px; gap: 2px; border-radius: var(--r-sm); background: var(--bg-seg-track); border: 1px solid var(--line); width: 100%; max-width: 100%; }'), 'global .seg default width: 100% and recessed track preserved')
  assert.ok(css.includes('.admin-security-seg { flex: none; width: auto; align-self: center; }'), 'security policy .seg sets width: auto on desktop/tablet')
  assert.ok(css.includes('.admin-security-seg { align-self: stretch; display: flex; width: 100%; }'), 'security policy .seg stretches full width below 760px')
  assert.ok(css.includes('.admin-sys-seg { flex: none; width: auto; }'), 'system settings .seg sets width: auto on desktop/tablet')
  assert.ok(css.includes('.admin-policy-seg { flex: none; width: auto; }'), 'corrald policy .seg sets width: auto on desktop/tablet')
  assert.ok(css.includes('@media (pointer: coarse) { .sm-nav-item { min-height: 44px; min-width: 44px; } }'), 'Settings modal nav entries meet 44px touch target minimum')
  assert.ok(css.includes('--row-min: 48px;') && css.includes('--row-min: 56px;') && css.includes('.setting { display: flex; align-items: center; gap: 16px; padding: 10px 0; min-height: var(--row-min);'), 'full-page Settings link rows meet >= 44px touch target minimum (48px fine / 56px coarse)')
}

// 4. Style guard: passes on real codebase and catches flex: none / flex: 0 0 auto without width: auto.
{
  const webRoot = fileURLToPath(new URL('..', import.meta.url))
  const tsxSources = []
  const walk = (d) => {
    for (const n of readdirSync(d)) {
      const p = join(d, n)
      if (statSync(p).isDirectory()) walk(p)
      else if (n.endsWith('.tsx')) tsxSources.push(readFileSync(p, 'utf8'))
    }
  }
  walk(join(webRoot, 'src'))
  const realCss = ['app.css', 'terminal.css'].map((f) => ({
    name: f,
    content: readFileSync(join(webRoot, 'src/styles', f), 'utf8'),
  }))
  assert.deepEqual(checkSegFlexRules(realCss, tsxSources), [], 'real stylesheets satisfy .seg flex+width guard')

  // Synthetic regressions must fail.
  const badFlexNone = checkSegFlexRules(
    [{ name: 'test.css', content: '.demo-seg { flex: none; align-self: center; }' }],
    ['<div className="seg demo-seg" />'],
  )
  assert.equal(badFlexNone.length, 1, 'guard catches flex: none without width: auto')

  const badFlexZero = checkSegFlexRules(
    [{ name: 'test.css', content: '.seg.inline-pick { flex: 0 0 auto; }' }],
    [],
  )
  assert.equal(badFlexZero.length, 1, 'guard catches flex: 0 0 auto on .seg.<mod> without width: auto')

  const badOnlyScopedWidth = checkSegFlexRules(
    [{ name: 'test.css', content: '.panel-seg { flex: none; } .panel.is-desk .panel-seg { width: auto; }' }],
    ['<div className="seg panel-seg" />'],
  )
  assert.equal(badOnlyScopedWidth.length, 1, 'guard rejects width: auto that only applies under .is-desk')

  // Valid patterns must pass.
  const validCases = checkSegFlexRules(
    [
      {
        name: 'test.css',
        content: [
          '.demo-seg { flex: none; width: auto; }',
          '.seg.inline-pick { flex: 0 0 auto; width: auto; }',
          '.seg-marks .agent-glyph { flex: none; }',
          '@media (max-width: 759.98px) { .demo-seg { width: 100%; } }',
        ].join('\n'),
      },
    ],
    ['<div className="seg demo-seg" />', '<div className="seg seg-marks" />'],
  )
  assert.deepEqual(validCases, [], 'guard accepts valid width: auto rules and descendant flex: none')
}

// 5. English UI font stack puts Latin fonts before CJK fonts so curly quotes render proportionally.
{
  const css = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')

  const rootMatch = /:root\s*\{[\s\S]*?--font-ui\s*:\s*([^;]+);[\s\S]*?--font-mono\s*:\s*([^;]+);/.exec(css)
  assert.ok(rootMatch, 'expected --font-ui and --font-mono in :root')
  const zhUiFonts = rootMatch[1].split(',').map((s) => s.trim().replace(/^['"]|['"]$/g, ''))
  assert.ok(zhUiFonts.includes('PingFang SC'), 'Chinese default font stack preserves PingFang SC')
  assert.ok(rootMatch[2].includes('JetBrains Mono'), 'monospace font stack remains untouched')

  const enMatch = /:root:lang\(en\)\s*\{[^}]*--font-ui\s*:\s*([^;]+);/.exec(css)
  assert.ok(enMatch, 'expected :root:lang(en) --font-ui override in app.css')
  const enFonts = enMatch[1].split(',').map((s) => s.trim().replace(/^['"]|['"]$/g, ''))
  const SYSTEM_KEYWORDS = new Set(['-apple-system', 'BlinkMacSystemFont', 'system-ui', 'ui-sans-serif', 'sans-serif'])
  const CJK_FONT_RE = /(?:PingFang|Hiragino|Microsoft YaHei|YaHei|Noto Sans CJK|Source Han|Heiti|Songti|SimHei|SimSun|WenQuanYi|STHeiti|STSong)/i

  const firstConcrete = enFonts.find((f) => !SYSTEM_KEYWORDS.has(f))
  assert.ok(firstConcrete, 'English --font-ui stack must list concrete Latin font families')
  assert.equal(CJK_FONT_RE.test(firstConcrete), false, `first concrete font in :root:lang(en) must not be a CJK font, got ${firstConcrete}`)

  const firstCjkIdx = enFonts.findIndex((f) => CJK_FONT_RE.test(f))
  const sysUiIdx = enFonts.indexOf('system-ui')
  assert.ok(firstCjkIdx > 0, 'English --font-ui stack keeps CJK fallback for mixed-language content')
  assert.ok(sysUiIdx >= 0 && firstCjkIdx > sysUiIdx, 'CJK fallback fonts must come after Latin system fonts in :root:lang(en)')
}

// 6. Security policy login lifetime card links to /admin/settings and handles deployment-config locks.
{
  const phase2Src = readFileSync(fileURLToPath(new URL('../src/pages/AdminPhase2.tsx', import.meta.url)), 'utf8')
  assert.equal(phase2Src.includes('admin.security.envReadonly'), false, 'AdminPhase2 must not reference removed envReadonly key')
  assert.match(phase2Src, /admin\.security\.timeoutsManaged/, 'AdminPhase2 renders editable System settings description')
  assert.match(phase2Src, /admin\.security\.timeoutsLocked/, 'AdminPhase2 renders deployment-config locked description')
  assert.match(phase2Src, /href="\/admin\/settings"[\s\S]*?admin\.security\.timeoutsOpenSettings/, 'AdminPhase2 links to /admin/settings when timeouts are editable')

  i18n.setLang('zh-CN')
  assert.equal(i18n.hasKey('admin.security.envReadonly'), false)
  assert.ok(i18n.t('admin.security.timeoutsManaged').includes('系统设置'))
  assert.ok(i18n.t('admin.security.timeoutsLocked').includes('部署配置'))
  assert.ok(!i18n.t('admin.security.timeoutsManaged').includes('！') && !i18n.t('admin.security.timeoutsLocked').includes('！'))

  i18n.setLang('en')
  assert.equal(i18n.hasKey('admin.security.envReadonly'), false)
  assert.ok(i18n.t('admin.security.timeoutsManaged').includes('System settings'))
  assert.ok(i18n.t('admin.security.timeoutsLocked').toLowerCase().includes('deployment configuration'))
}

console.log('admin-ux: all tests passed')
