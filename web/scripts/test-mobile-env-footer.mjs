import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

const convoSrc = readSrc('../src/terminal/Conversation.tsx')
const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
const mobileTermSrc = readSrc('../src/pages/MobileTerminalsPage.tsx')
const termCss = readSrc('../src/styles/terminal.css')
const appCss = readSrc('../src/styles/app.css')

// =============================================================================
// 1. ComposerEnvSlotOf / ComposerEnvTrailingSlot & Runs in-env portal wiring
// =============================================================================
{
  assert.match(
    convoSrc,
    /export const ComposerEnvSlotOf = createContext<\(\(el: HTMLElement \| null\) => void\) \| null>\(null\)/,
    'Conversation.tsx must export ComposerEnvSlotOf context',
  )
  assert.match(
    convoSrc,
    /export function ComposerEnvTrailingSlot\(\)\s*\{\s*const set = useContext\(ComposerEnvSlotOf\)\s*return set \? <span className="composer-env-trailing" ref=\{set\} \/> : null\s*\}/s,
    'Conversation.tsx must export ComposerEnvTrailingSlot rendering .composer-env-trailing',
  )
  assert.match(
    convoSrc,
    /const \[envSlot, setEnvSlot\] = useState<HTMLElement \| null>\(null\)/,
    'Conversation must hold envSlot state',
  )
  assert.match(
    convoSrc,
    /<ComposerEnvSlotOf\.Provider value=\{!termShown && !inWb \? setEnvSlot : null\}>/,
    'Conversation must provide setEnvSlot only when !termShown && !inWb',
  )
  assert.match(
    convoSrc,
    /envAt=\{!head && !inWb \? envSlot : undefined\}/,
    'runsAt must pass envAt={!head && !inWb ? envSlot : undefined} to Runs',
  )
  assert.match(
    convoSrc,
    /const inEnv = !head && !statusAt && toComposer && !!envAt/,
    'Runs must gate inEnv on toComposer so waits/askHides/panelOpen/composerDisabled fall back to full-width .convo-runs row instead of crowding .composer-env-trailing',
  )
  assert.match(
    convoSrc,
    /if \(inEnv && modeToComposer && toComposer && !goal && !onSide && !where && !showCtxBtn\)\s*\{\s*return \(\s*<>\s*\{modelPart\}\s*\{popPortal\}\s*<\/>\s*\)\s*\}/s,
    'Runs must early-return without portaling an empty .convo-runs when inEnv has no trailing items',
  )
  assert.match(
    convoSrc,
    /inEnv \? ' in-env' : ''/,
    'Runs must append .in-env class when portaling into composer-env-footer',
  )
  assert.match(
    convoSrc,
    /\{!head && !inEnv && <span className="spacer" \/>\}/,
    'Runs must omit .spacer when inEnv is true',
  )
  assert.match(
    convoSrc,
    /\{meta\.branch && !head && !inEnv && \(/,
    'Runs must not duplicate .convo-runs-branch when inEnv is true',
  )
  assert.match(
    convoSrc,
    /\{statusAt \? createPortal\(row, statusAt\) : inEnv && envAt \? createPortal\(row, envAt\) : row\}/,
    'Runs must portal row to envAt when inEnv and fall back to inline row when composer has no slot (e.g. pi readonly)',
  )

  // AgentsChat.tsx ComposerBox wiring
  assert.match(
    agentsChatSrc,
    /const hasEnvSlot = useContext\(ComposerEnvSlotOf\) !== null/,
    'ComposerBox must subscribe to ComposerEnvSlotOf',
  )
  assert.match(
    agentsChatSrc,
    /\{\(hostName \|\| envCwd \|\| gitBranch \|\| hasEnvSlot\) && \(\s*<div className="composer-env-footer" data-composer-env="">/s,
    'ComposerBox must render .composer-env-footer when env info or envSlot is present (and omit on desktop single-pane where both are absent)',
  )
  assert.match(
    agentsChatSrc,
    /<div className="composer-env-left">[\s\S]*?<\/div>\s*\)\}\s*<ComposerEnvTrailingSlot \/>/s,
    'ComposerBox .composer-env-footer must split left env metadata and trailing slot',
  )
  assert.match(
    agentsChatSrc,
    /<div className="composer is-readonly">/,
    'pi read-only composer fallback must remain intact (envSlot stays null -> Runs renders inline in .convo-dock)',
  )
  console.log('1/5 ComposerEnvSlotOf / Runs in-env portal & pi readonly fallback: passed')
}

// =============================================================================
// 2. terminal.css compact single-row footer, touch ::after hit area & kb-open
// =============================================================================
{
  assert.match(
    termCss,
    /\.composer-env-footer\s*\{[^}]*display:\s*flex;[^}]*justify-content:\s*space-between;[^}]*min-height:\s*22px;[^}]*font-size:\s*var\(--fs-note\);[^}]*line-height:\s*var\(--lh-note\);[^}]*overflow:\s*visible;/s,
    'terminal.css .composer-env-footer must be a compact single-row --fs-note flex bar with overflow: visible',
  )
  assert.match(
    termCss,
    /\.composer-env-footer:not\(:has\(\.composer-env-host,\s*\.composer-env-cwd,\s*\.composer-env-branch,\s*\.convo-runs\)\)\s*\{\s*display:\s*none;\s*\}/,
    'terminal.css must hide empty .composer-env-footer without unmounting slot ref',
  )
  assert.match(
    termCss,
    /\.composer-env-left\s*\{[^}]*flex:\s*1 1 auto;[^}]*min-width:\s*0;[^}]*overflow-x:\s*clip;[^}]*overflow-y:\s*visible;/s,
    'terminal.css .composer-env-left must shrink and clip horizontally without clipping vertical ::after hit targets',
  )
  assert.match(
    termCss,
    /\.composer-env-trailing\s*\{[^}]*flex:\s*0 0 auto;[^}]*margin-left:\s*auto;/s,
    'terminal.css .composer-env-trailing must stay right-aligned and non-shrinking',
  )
  assert.match(
    termCss,
    /\.composer-env-cwd\s*\{[^}]*position:\s*relative;[^}]*overflow:\s*visible;/s,
    'terminal.css .composer-env-cwd must not clip its ::after touch hit area',
  )
  assert.match(
    termCss,
    /\.composer-env-cwd-text\s*\{[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/s,
    'terminal.css .composer-env-cwd-text must handle path ellipsis truncation',
  )
  assert.match(
    termCss,
    /\.convo-runs\.in-env\s*\{[^}]*margin:\s*0;[^}]*min-height:\s*20px;[^}]*font-size:\s*var\(--fs-note\);[^}]*line-height:\s*var\(--lh-note\);/s,
    'terminal.css .convo-runs.in-env must match --fs-note compact baseline',
  )
  assert.match(
    termCss,
    /\.convo-runs\.in-env \.convo-runs-item\s*\{[^}]*position:\s*relative;[^}]*padding:\s*2px 5px;/s,
    'terminal.css .convo-runs.in-env .convo-runs-item must override coarse 13px vertical padding bloat',
  )
  assert.match(
    termCss,
    /\.convo-runs\.in-env \.convo-runs-via\s*\{\s*overflow:\s*visible;\s*\}/,
    'terminal.css .convo-runs.in-env .convo-runs-via must keep overflow: visible so ::after touch target is not clipped',
  )

  // Ordering: .convo-runs.in-env must appear AFTER the coarse .convo-runs-item 13px rule
  const coarseRunsIdx = termCss.indexOf('.convo-runs-item { padding-top: 13px; padding-bottom: 13px; }')
  const inEnvItemIdx = termCss.indexOf('.convo-runs.in-env .convo-runs-item {')
  assert.ok(coarseRunsIdx > 0 && inEnvItemIdx > coarseRunsIdx, '.convo-runs.in-env .convo-runs-item must appear AFTER coarse 13px rule')

  // Transparent ::after expanded touch target (top: -6px so it never intrudes into .composer-box toolbar above; 6 + 20 + 18 >= 44px tall and >= 44px wide even on single-char ~)
  assert.match(
    termCss,
    /\.composer-env-cwd\s*\{[^}]*padding:\s*2px 4px;/s,
    'terminal.css .composer-env-cwd must use padding: 2px 4px to match .convo-runs.in-env .convo-runs-item height',
  )
  assert.match(
    termCss,
    /button\.composer-env-cwd::after,\s*\.convo-runs\.in-env button\.convo-runs-item::after\s*\{[^}]*content:\s*'';[^}]*position:\s*absolute;[^}]*top:\s*-6px;[^}]*bottom:\s*-18px;[^}]*left:\s*min\(-4px,\s*calc\(50% - 22px\)\);[^}]*right:\s*min\(-4px,\s*calc\(50% - 22px\)\);/s,
    'terminal.css must expand coarse touch hit target via transparent ::after (>=44px WxH) without bloating visual height or overlapping composer toolbar',
  )

  // Mobile safe-area tightening & kb-open hardening inside @media (max-width: 759.98px)
  assert.match(
    termCss,
    /html:not\(\.kb-open\) \.convo-dock\s*\{\s*padding-bottom:\s*max\(16px,\s*env\(safe-area-inset-bottom,\s*0px\)\);\s*\}/,
    'terminal.css must reserve >= 16px bottom padding on zero-safe-area phones so the 44px ::after touch target stays inside viewport',
  )
  assert.match(
    termCss,
    /html\.kb-open \.convo-dock > \.convo-runs:not\(\.in-composer\)\s*\{\s*display:\s*none;\s*\}/,
    'terminal.css must hide fallback direct-child .convo-runs under html.kb-open on phones',
  )
  assert.match(
    termCss,
    /html\.kb-open \.convo-dock\s*\{\s*gap:\s*4px;\s*\}/,
    'terminal.css must tighten .convo-dock gap to 4px under html.kb-open on phones',
  )
  console.log('2/5 terminal.css compact env footer, touch ::after & kb-open rules: passed')
}

// =============================================================================
// 3. AgentsChat.tsx phone ⋮ more() menu gates tabs.menu.window on onOpenTab
// =============================================================================
{
  const moreIdx = agentsChatSrc.indexOf('const more = (): (MenuItem | null)[] => [')
  assert.ok(moreIdx > 0, 'AgentsChat.tsx must define more() menu')
  const moreSlice = agentsChatSrc.slice(moreIdx, moreIdx + 4000)
  assert.match(
    moreSlice,
    /onOpenTab\s*\?\s*\{\s*label:\s*t\('tabs\.menu\.window'\),\s*icon:\s*<ExternalLink size=\{16\} \/>,\s*onSelect:\s*\(\) => openInNewAgentWindow\(chatAddress\(cur, exitedAgentsOn\)\)\s*\}\s*:\s*null,/,
    'AgentsChat.tsx more() must gate tabs.menu.window behind onOpenTab so phones hide desktop-only open-in-new-window',
  )
  console.log('3/5 AgentsChat.tsx more() tabs.menu.window onOpenTab gate: passed')
}

// =============================================================================
// 4. MobileTerminalsPage.tsx & mobileTerminalActiveRowLabels host_name dedupe
// =============================================================================
{
  assert.match(
    mobileTermSrc,
    /mobileTerminalActiveRowLabels\(s, activeList\)/,
    'MobileTerminalsPage.tsx must use mobileTerminalActiveRowLabels to deduplicate host_name',
  )

  const i18nStubUrl = toDataUrl(`
    export function t(k, p) {
      if (k === 'tabs.shell') return 'Shell'
      if (k === 'tabs.shellN') return 'Shell ' + p.n
      if (k === 'newAgent.sessionDefault') return 'Default'
      if (k === 'newAgent.sessionNumbered') return 'Session ' + p.n
      return k
    }
  `)
  const sessionNameUrl = toDataUrl(
    transpile(readSrc('../src/terminal/sessionName.ts')).replace(/from\s+['"]\.\.\/i18n['"]/, `from '${i18nStubUrl}'`),
  )
  const { mobileTerminalActiveRowLabels, filterUnattachedDiscoveredShells } = await import(sessionNameUrl)

  const baseShell = {
    id: 's1',
    host_id: 1,
    host_name: '192.168.100.230',
    persistence: 'herdr',
    mux_session: 'default',
    display_name: '',
    created_at: 100,
  }
  // Empty display_name: title falls back to host_name, subtitle must NOT repeat host_name
  assert.deepEqual(mobileTerminalActiveRowLabels(baseShell, [baseShell]), {
    title: '192.168.100.230',
    subtitle: 'Default',
  })

  // display_name identical to host_name: subtitle resolves underlying mux name without repeating host_name/display_name
  const sameName = { ...baseShell, id: 's2', display_name: '192.168.100.230' }
  assert.deepEqual(mobileTerminalActiveRowLabels(sameName, [sameName]), {
    title: '192.168.100.230',
    subtitle: 'Default',
  })

  // Distinct display_name: subtitle retains host_name · underlying mux session name without repeating display_name
  const named = { ...baseShell, id: 's3', display_name: 'build-box', persistence: 'tmux', mux_session: 'work' }
  assert.deepEqual(mobileTerminalActiveRowLabels(named, [named]), {
    title: 'build-box',
    subtitle: '192.168.100.230 · work',
  })

  // Plain SSH shells without display_name: numbered cleanly without duplicate IP
  const plainA = { id: 'p1', host_id: 2, host_name: '10.0.0.5', persistence: 'ssh', display_name: '', created_at: 10 }
  const plainB = { id: 'p2', host_id: 2, host_name: '10.0.0.5', persistence: 'ssh', display_name: '', created_at: 20 }
  assert.deepEqual(mobileTerminalActiveRowLabels(plainA, [plainA, plainB]), {
    title: '10.0.0.5',
    subtitle: 'Shell 1',
  })
  assert.deepEqual(mobileTerminalActiveRowLabels(plainB, [plainA, plainB]), {
    title: '10.0.0.5',
    subtitle: 'Shell 2',
  })

  // Missing host_name: title falls back to id, subtitle is which
  const noHost = { id: 's4', host_id: 3, host_name: '', persistence: 'ssh', display_name: '', created_at: 30 }
  assert.deepEqual(mobileTerminalActiveRowLabels(noHost, [noHost]), {
    title: 's4',
    subtitle: 'Shell',
  })

  // Discovered persistent shells exclude sessions already open in activeList
  assert.match(
    mobileTermSrc,
    /const discoveredList = filterUnattachedDiscoveredShells\(shells, activeList\)/,
    'MobileTerminalsPage.tsx must filter out discovered shells already present in activeList',
  )
  assert.match(
    mobileTermSrc,
    /discoveredList\.length === 0[\s\S]*?discoveredList\.map\(\(sh\) =>/,
    'MobileTerminalsPage.tsx must render discoveredList in discovered shells section',
  )
  const shAttachedActive = { host_id: 1, mux_kind: 'herdr', session_name: 'default', attached_session_id: 's1' }
  const shAttachedOther = { host_id: 1, mux_kind: 'tmux', session_name: 'ops', attached_session_id: 's_other' }
  const shUnattached = { host_id: 1, mux_kind: 'tmux', session_name: 'dev', attached_session_id: '' }
  const filtered = filterUnattachedDiscoveredShells(
    [shAttachedActive, shAttachedOther, shUnattached],
    [{ id: 's1' }],
  )
  assert.deepEqual(
    filtered.map((x) => x.session_name),
    ['ops', 'dev'],
    'filterUnattachedDiscoveredShells must omit shells whose attached_session_id is already in activeList',
  )
  console.log('4/5 MobileTerminalsPage host_name & discovered shell deduplication: passed')
}

// =============================================================================
// 5. Phone ⋮ bottom sheet menu max-height, inner scroll & pinned Cancel button
// =============================================================================
{
  assert.match(
    appCss,
    /\.sheet-list\s*>\s*\*\s*\{\s*flex:\s*none;\s*\}/,
    'app.css must prevent flex shrinking of items inside scrollable .sheet-list',
  )
  assert.match(
    appCss,
    /\.sheet-list \.menu-item\s*\{[^}]*min-height:\s*46px;/s,
    'app.css .sheet-list .menu-item must use compact 46px min-height (>= 44px touch target)',
  )
  assert.match(
    appCss,
    /\.sheet-list \.menu-item:has\(\.menu-hint\)\s*\{\s*min-height:\s*52px;\s*\}/,
    'app.css two-line .sheet-list .menu-item:has(.menu-hint) must keep 52px min-height',
  )
  assert.match(
    appCss,
    /@media \(max-width:\s*520px\)\s*\{[\s\S]*?\.overlay\.sheet-mode > \.dialog:has\(> \.sheet-list\)\s*\{[^}]*max-height:\s*min\(78dvh,\s*calc\(var\(--vv-h,\s*100dvh\) - 64px\)\);[^}]*overflow:\s*hidden;/s,
    'app.css must cap phone sheet menu height to 78dvh / --vv-h - 64px with outer overflow hidden',
  )
  assert.match(
    appCss,
    /\.overlay\.sheet-mode > \.dialog > \.sheet-list\s*\{[^}]*flex:\s*1 1 auto;[^}]*min-height:\s*0;[^}]*overflow-y:\s*auto;[^}]*overscroll-behavior:\s*contain;/s,
    'app.css .sheet-list must be the inner vertical scroll container inside sheet-mode dialog',
  )
  assert.match(
    appCss,
    /\.overlay\.sheet-mode > \.dialog > \.sheet-list \+ \.btn-block\s*\{[^}]*flex:\s*none;[^}]*margin-top:\s*8px;/s,
    'app.css must pin Cancel .btn-block at bottom of sheet-mode dialog',
  )
  const genericSheetCap = appCss.indexOf('@media (max-width: 520px) { .sheet-mode .dialog { max-height:')
  const listSheetCap = appCss.indexOf('.overlay.sheet-mode > .dialog:has(> .sheet-list) {')
  assert.ok(genericSheetCap > 0 && listSheetCap > genericSheetCap, '.overlay.sheet-mode > .dialog:has(> .sheet-list) cap must appear AFTER generic .sheet-mode .dialog rule')
  console.log('5/5 phone sheet-list max-height, inner scroll & pinned Cancel button: passed')
}

console.log('mobile env footer & related mobile UI tests: ok')
