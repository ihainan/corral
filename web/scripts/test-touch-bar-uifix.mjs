import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

const termCss = readSrc('../src/styles/terminal.css')
const appCss = readSrc('../src/styles/app.css')
const dockSrc = readSrc('../src/terminal/dock.tsx')
const i18nSrc = readSrc('../src/i18n.ts')

// Extract every @media block whose prelude mentions pointer: coarse or any-pointer: coarse.
function extractCoarseMediaBlocks(css) {
  const blocks = []
  const re = /@media\s+[^{]*\b(?:any-)?pointer\s*:\s*coarse\b[^{]*\{/g
  let m
  while ((m = re.exec(css)) !== null) {
    const start = m.index
    const open = css.indexOf('{', start)
    let depth = 0
    for (let i = open; i < css.length; i++) {
      if (css[i] === '{') depth++
      else if (css[i] === '}') {
        depth--
        if (depth === 0) {
          blocks.push(css.slice(start, i + 1))
          break
        }
      }
    }
  }
  return blocks
}

// Parse simple CSS declarations inside a rule matching a given selector regex.
function findRules(block, selectorRe) {
  const body = block.slice(block.indexOf('{') + 1, block.lastIndexOf('}')).replace(/\/\*[\s\S]*?\*\//g, '')
  const out = []
  const ruleRe = /([^{}]+)\{([^{}]*)\}/g
  let m
  while ((m = ruleRe.exec(body)) !== null) {
    const selectors = m[1].split(',').map((s) => s.trim())
    if (selectors.some((s) => selectorRe.test(s))) {
      out.push({ selector: m[1].trim(), decls: m[2] })
    }
  }
  return out
}

function parseInset(decls) {
  const m = /\binset\s*:\s*(-?\d+)px(?:\s+(-?\d+)px)?(?:\s+(-?\d+)px)?(?:\s+(-?\d+)px)?;/.exec(decls)
  if (!m) return null
  const top = Number(m[1])
  const right = Number(m[2] ?? m[1])
  const bottom = Number(m[3] ?? m[1])
  const left = Number(m[4] ?? m[2] ?? m[1])
  return { top, right, bottom, left }
}

function parseVerticalInset(decls) {
  const ins = parseInset(decls)
  return ins ? { top: ins.top, bottom: ins.bottom } : null
}

// Extract every @media block whose prelude is (or includes) hover: none.
function extractHoverNoneBlocks(css) {
  const blocks = []
  const re = /@media\s+[^{]*\bhover\s*:\s*none\b[^{]*\{/g
  let m
  while ((m = re.exec(css)) !== null) {
    const start = m.index
    const open = css.indexOf('{', start)
    let depth = 0
    for (let i = open; i < css.length; i++) {
      if (css[i] === '{') depth++
      else if (css[i] === '}') {
        depth--
        if (depth === 0) {
          blocks.push(css.slice(start, i + 1))
          break
        }
      }
    }
  }
  return blocks
}

// 1. Queue bar coarse-pointer guard (terminal.css)
{
  const coarseBlocks = extractCoarseMediaBlocks(termCss)
  assert.ok(coarseBlocks.length > 0, 'expected coarse @media blocks in terminal.css')

  let sawQueueNowAfter = false
  let sawQueueSumAfter = false
  let sawQueueHeadPad = false

  for (const block of coarseBlocks) {
    // .convo-queue-now and .convo-queue-sum-btn must not be inflated to >= 40px visually.
    for (const { selector, decls } of findRules(block, /\.convo-queue-(?:now|sum-btn)$/)) {
      for (const prop of decls.matchAll(/\b(?:min-)?height\s*:\s*(\d+(?:\.\d+)?)px/g)) {
        const px = Number(prop[1])
        assert.ok(px < 40, `${selector} in coarse @media must stay visually compact (<40px), got ${px}px`)
      }
    }

    for (const { decls } of findRules(block, /\.convo-queue-now::after$/)) {
      const ins = parseVerticalInset(decls)
      assert.ok(ins, 'expected inset on .convo-queue-now::after')
      // 28px border-box with 1px border => 26px padding-box; vertical hit height must reach >= 44px.
      const hitH = 26 - ins.top - ins.bottom
      assert.ok(hitH >= 44, `expected .convo-queue-now touch hit height >= 44px, got ${hitH}px`)
      sawQueueNowAfter = true
    }

    for (const { decls } of findRules(block, /\.convo-queue-sum-btn::after$/)) {
      const ins = parseVerticalInset(decls)
      assert.ok(ins, 'expected inset on .convo-queue-sum-btn::after')
      // 28px borderless box (4px top/bottom padding + 20px line-height); hit height >= 44px.
      const hitH = 28 - ins.top - ins.bottom
      assert.ok(hitH >= 44, `expected .convo-queue-sum-btn touch hit height >= 44px, got ${hitH}px`)
      sawQueueSumAfter = true
    }

    for (const { decls } of findRules(block, /\.convo-queue-head$/)) {
      const padM = /\bpadding\s*:\s*(\d+)px/.exec(decls)
      if (padM && Number(padM[1]) >= 6) sawQueueHeadPad = true
    }
  }

  assert.ok(sawQueueNowAfter, 'expected .convo-queue-now::after touch hit-area rule in coarse @media')
  assert.ok(sawQueueSumAfter, 'expected .convo-queue-sum-btn::after touch hit-area rule in coarse @media')
  assert.ok(sawQueueHeadPad, 'expected .convo-queue-head >= 6px vertical padding in coarse @media')
}

// 2. Desk bar breathing room & .admin-notice-close overflow guard (app.css)
{
  const coarseBlocks = extractCoarseMediaBlocks(appCss)
  assert.ok(coarseBlocks.length > 0, 'expected coarse @media blocks in app.css')

  let sawDeskBarHeight = false
  let sawDeskBarPadding = false
  let sawNoticeCloseReset = false

  for (const block of coarseBlocks) {
    for (const { decls } of findRules(block, /\.page\.page-desk$/)) {
      const m = /--desk-bar-h\s*:\s*(\d+)px/.exec(decls)
      if (m) {
        // 44px select + 2*6px breathing room + 1px border-bottom >= 57px.
        assert.ok(Number(m[1]) >= 57, `expected --desk-bar-h >= 57px on coarse pointer, got ${m[1]}px`)
        sawDeskBarHeight = true
      }
    }

    for (const { decls } of findRules(block, /^\.desk-bar$/)) {
      const pt = /padding-top\s*:\s*(\d+)px/.exec(decls)
      const pb = /padding-bottom\s*:\s*(\d+)px/.exec(decls)
      if (pt && pb) {
        assert.ok(Number(pt[1]) >= 6 && Number(pb[1]) >= 6, 'expected .desk-bar touch vertical padding >= 6px')
        sawDeskBarPadding = true
      }
    }

    // .audit-desk-bar .desk-btn should rely on .desk-btn's ::after hit target, not force 44px height.
    for (const { decls } of findRules(block, /\.audit-desk-bar\s+\.desk-btn$/)) {
      for (const prop of decls.matchAll(/\b(?:min-)?height\s*:\s*(\d+(?:\.\d+)?)px/g)) {
        assert.ok(Number(prop[1]) < 40, `.audit-desk-bar .desk-btn should not force >= 40px box height, got ${prop[1]}px`)
      }
    }

    for (const { decls } of findRules(block, /\.admin-notice-close::after$/)) {
      if (/\binset\s*:\s*0\b/.test(decls)) sawNoticeCloseReset = true
    }
  }

  assert.ok(sawDeskBarHeight, 'expected --desk-bar-h >= 57px in app.css coarse @media')
  assert.ok(sawDeskBarPadding, 'expected .desk-bar vertical padding >= 6px in app.css coarse @media')
  assert.ok(sawNoticeCloseReset, 'expected .admin-notice-close::after { inset: 0 } in app.css coarse @media')
}

// 3. Dock Changes bar must not stay stuck on common.loading when finished (dock.tsx)
{
  assert.doesNotMatch(dockSrc, /\{c\.sub\s*\?\?\s*t\('common\.loading'\)\}/, 'DockChanges must gate common.loading on loading state, not c.sub ?? common.loading')
}

// 4. English i18n keys fixed for proper singular/plural must no longer contain "(s)"
{
  const enStart = i18nSrc.indexOf('const en: Record<Key, string> = {')
  assert.ok(enStart >= 0, 'expected en dictionary in i18n.ts')
  const zhBlock = i18nSrc.slice(0, enStart)
  const enBlock = i18nSrc.slice(enStart)

  const checkedKeys = [
    'convo.queuedPics',
    'convo.queuedPicsOne',
    'herdr.waiting',
    'herdr.waitingOne',
    'convo.waitingAgents',
    'convo.waitingAgentsOne',
    'convo.gotImages',
    'convo.gotImagesOne',
    'convo.gotTools',
    'convo.gotToolsOne',
    'convo.bgSubagentCount',
    'convo.bgSubagentCountOne',
    'convo.bgCmdCount',
    'convo.bgCmdCountOne',
    'convo.bgWaitingWithCmds',
    'convo.bgRunningMixed',
    'convo.gone.said',
    'convo.gone.saidOne',
    'push.testPartial',
    'push.testPartialOne',
    'admin.sysSettings.unsavedCount',
    'admin.sysSettings.unsavedCountOne',
    'tabs.endSessionBodyAgents',
    'tabs.endSessionBodyAgentsOne',
    'tabs.endSessionBodyHerdrDefaultAgents',
    'tabs.endSessionBodyHerdrDefaultAgentsOne',
    'tabs.closeManyFailedSummary',
    'tabs.closeManyFailedSummaryOne',
    'newAgent.dirPicker.onlyHidden',
    'newAgent.dirPicker.onlyHiddenOne',
    'reply.partialSent',
    'reply.partialSentOne',
    'files.leaveBody',
    'files.leaveBodyOne',
    'admin.deleteDoneRecordingsFailed',
    'admin.deleteDoneRecordingsFailedOne',
    'corrald.usersOthers',
    'corrald.usersOthersOne',
    'corrald.removeOthers',
    'corrald.removeOthersOne',
    'hosts.activeSessionCount',
    'hosts.activeSessionCountOne',
    'hosts.portForwardCount',
    'hosts.portForwardCountOne',
    'hosts.deleteActiveBoth',
    'hosts.deleteActiveSessions',
    'hosts.deleteActiveSessionsOne',
    'hosts.deleteActiveForwards',
    'hosts.deleteActiveForwardsOne',
    'hosts.deleteCorraldSubOthers',
    'hosts.deleteCorraldSubOthersOne',
  ]

  const extractVal = (block, key) => {
    const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    const m = new RegExp(`'${escaped}'\\s*:\\s*'((?:\\\\'|[^'])*)'`).exec(block)
    return m ? m[1] : null
  }

  for (const key of checkedKeys) {
    const zhVal = extractVal(zhBlock, key)
    const enVal = extractVal(enBlock, key)
    assert.ok(zhVal !== null, `missing zh-CN key: ${key}`)
    assert.ok(enVal !== null, `missing en key: ${key}`)
    assert.ok(!enVal.includes('(s)'), `en key ${key} must not contain "(s)": ${enVal}`)
  }
}

// 5. Compact 32px icon buttons in 44px bars with >= 44px ::after hit area (terminal.css)
{
  const coarseBlocks = extractCoarseMediaBlocks(termCss)
  assert.ok(coarseBlocks.length > 0, 'expected coarse @media blocks in terminal.css')

  const checkCompactIconBtn = (label, boxRe, afterRe) => {
    let sawBox = false
    let sawAfter = false
    let boxW = 32
    let boxH = 32

    for (const block of coarseBlocks) {
      for (const { selector, decls } of findRules(block, boxRe)) {
        for (const prop of decls.matchAll(/\b(?:min-)?(width|height)\s*:\s*(\d+(?:\.\d+)?)px/g)) {
          const px = Number(prop[2])
          assert.ok(px < 40, `${label} (${selector}) in coarse @media must stay < 40px visually, got ${prop[1]}: ${px}px`)
          if (prop[1] === 'width') boxW = px
          if (prop[1] === 'height') boxH = px
          sawBox = true
        }
      }
      for (const { decls } of findRules(block, afterRe)) {
        const ins = parseInset(decls)
        if (!ins) continue
        const hitW = boxW - ins.left - ins.right
        const hitH = boxH - ins.top - ins.bottom
        assert.ok(hitW >= 44 && hitH >= 44, `${label}::after touch hit area must reach >= 44x44, got ${hitW}x${hitH}`)
        sawAfter = true
      }
    }

    assert.ok(sawBox, `expected compact visual size rule for ${label} in coarse @media`)
    assert.ok(sawAfter, `expected ::after >= 44px hit-area rule for ${label} in coarse @media`)
  }

  checkCompactIconBtn('.convo-tray-head > .icon-btn', /\.convo-tray-head\s*>\s*\.icon-btn$/, /\.convo-tray-head\s*>\s*\.icon-btn::after$/)
  checkCompactIconBtn('.term-tab-x', /^\.term-tab-x$/, /^\.term-tab-x::after$/)
  checkCompactIconBtn('.list-toolbar .list-order-btn', /\.list-toolbar\s+\.list-order-btn$/, /\.list-toolbar\s+\.list-order-btn::after$/)
  checkCompactIconBtn('.list-toolbar .list-new-btn', /\.list-toolbar\s+\.list-new-btn$/, /\.list-toolbar\s+\.list-new-btn::after$/)
  checkCompactIconBtn('.list-toolbar .list-search-btn', /\.list-toolbar\s+\.list-search-btn$/, /\.list-toolbar\s+\.list-search-btn::after$/)
}

// 6. @media (hover: none) sticky-hover suppression for shared base button classes (app.css & terminal.css)
{
  const appHoverNone = extractHoverNoneBlocks(appCss)
  const termHoverNone = extractHoverNoneBlocks(termCss)
  assert.ok(appHoverNone.length > 0, 'expected @media (hover: none) block in app.css')
  assert.ok(termHoverNone.length > 0, 'expected @media (hover: none) block in terminal.css')

  const assertCovered = (file, blocks, expected) => {
    const joined = blocks.join('\n')
    assert.ok(!/!important\b/.test(joined), `${file} @media (hover: none) must not use !important`)
    for (const [label, re] of expected) {
      const matched = blocks.some((b) => findRules(b, re).length > 0)
      assert.ok(matched, `${file} @media (hover: none) must cover ${label}`)
    }
  }

  assertCovered('app.css', appHoverNone, [
    ['.icon-btn:hover', /^\.icon-btn:hover\b/],
    ['.btn:hover', /^\.btn:hover\b/],
    ['.btn-primary:hover', /^\.btn-primary:hover\b/],
    ['.btn-danger:hover', /^\.btn-danger:hover\b/],
    ['.btn-danger-ghost:hover', /^\.btn-danger-ghost:hover\b/],
    ['.btn-ghost:hover', /^\.btn-ghost:hover\b/],
    ['.link-btn:hover', /^\.link-btn:hover\b/],
    ['.menu-item:hover', /^\.menu-item:hover\b/],
    ['.menu-act-btn:hover', /^\.menu-act-btn:hover\b/],
    ['.wb-rail-item:hover', /^\.wb-rail-item:hover\b/],
    ['.wb-status-item.is-btn:hover', /^\.wb-status-item\.is-btn:hover\b/],
    ['.nav-item:hover', /^\.nav-item:hover\b/],
    ['.seg button:hover', /^\.seg\s+button:hover\b/],
    ['.row-main:hover', /^\.row-main:hover\b/],
  ])

  assertCovered('terminal.css', termHoverNone, [
    ['.term-root .icon-btn:hover', /^\.term-root\s+\.icon-btn:hover\b/],
    ['.term-root .convo .btn-ghost:hover', /^\.term-root\s+\.convo\s+\.btn-ghost:hover\b/],
    ['.term-root .term-ended .btn-ghost:hover', /^\.term-root\s+\.term-ended\s+\.btn-ghost:hover\b/],
    ['.copy-bar .btn:hover', /^\.copy-bar\s+\.btn:hover\b/],
    ['.convo-ask-text .btn:hover', /^\.convo-ask-text\s+\.btn:hover\b/],
    ['.term-root .link-btn:hover', /^\.term-root\s+\.link-btn:hover\b/],
    ['.term-root .menu-item:hover', /^\.term-root\s+\.menu-item:hover\b/],
    ['.convo-tray-tab:hover', /^\.convo-tray-tab:hover\b/],
    ['.term-tab-x:hover', /^\.term-tab-x:hover\b/],
    ['.list-order-btn:hover', /^\.list-order-btn:hover\b/],
    ['.list-new-btn:hover', /^\.list-new-btn:hover\b/],
    ['.list-search-btn:hover', /^\.list-search-btn:hover\b/],
  ])

  // 7. @media (hover: none) rules must not clobber selected/checked/current/pressed states.
  const collectHoverNoneSelectors = (blocks) => {
    const out = []
    for (const block of blocks) {
      const body = block.slice(block.indexOf('{') + 1, block.lastIndexOf('}')).replace(/\/\*[\s\S]*?\*\//g, '')
      const ruleRe = /([^{}]+)\{([^{}]*)\}/g
      let m
      while ((m = ruleRe.exec(body)) !== null) {
        for (const sel of m[1].split(',').map((s) => s.trim()).filter(Boolean)) {
          out.push(sel)
        }
      }
    }
    return out
  }

  const allHoverNoneSelectors = [
    ...collectHoverNoneSelectors(appHoverNone).map((sel) => ({ file: 'app.css', sel })),
    ...collectHoverNoneSelectors(termHoverNone).map((sel) => ({ file: 'terminal.css', sel })),
  ]

  const stateGuards = [
    ['.convo-ask-opt', /\.convo-ask-opt(?![\w-])/, /:not\(\.is-ticked\)/, '.is-ticked'],
    ['.convo-list-row', /\.convo-list-row(?![\w-])/, /:not\(\[aria-current=['"]true['"]\]\)/, "[aria-current='true']"],
    ['.convo-tray-tab', /\.convo-tray-tab(?![\w-])/, /:not\(\[aria-selected=['"]true['"]\]\)/, "[aria-selected='true']"],
    ['.gch-tab', /\.gch-tab(?![\w-])/, /:not\(\[aria-selected=['"]true['"]\]\)/, "[aria-selected='true']"],
    ['.list-order-btn', /\.list-order-btn(?![\w-])/, /:not\(\.is-active\)/, '.is-active'],
    ['.seg button', /\.seg\s+button(?![\w-])/, /:not\(\[aria-pressed=['"]true['"]\]\)/, "[aria-pressed='true']"],
    ['.wb-rail-item', /\.wb-rail-item(?![\w-])/, /:not\(\[aria-current=['"]page['"]\]\)/, "[aria-current='page']"],
    ['.nav-item', /\.nav-item(?![\w-])/, /:not\(\[aria-current=['"]page['"]\]\)/, "[aria-current='page']"],
  ]

  const stripWhereAndNot = (sel) => {
    let prev = sel
    for (let i = 0; i < 4; i++) {
      const next = prev.replace(/:(?:where|not)\([^()]*\)/g, '')
      if (next === prev) break
      prev = next
    }
    return prev
  }

  for (const { file, sel } of allHoverNoneSelectors) {
    if (!/:hover\b/.test(sel)) continue
    const target = stripWhereAndNot(sel)
    for (const [label, targetRe, guardRe, requiredState] of stateGuards) {
      if (targetRe.test(target)) {
        assert.match(sel, guardRe, `${file} @media (hover: none) rule for ${label} must exclude ${requiredState}: ${sel}`)
      }
    }
  }

  // Base .icon-btn, .btn, and .btn-ghost rules must preserve [aria-pressed='true'].
  for (const { file, sel } of allHoverNoneSelectors) {
    if (/^(?:\.term-root\s+)?\.icon-btn:hover\b/.test(sel)) {
      assert.match(sel, /:not\(\[aria-pressed=['"]true['"]\]\)/, `${file} base .icon-btn:hover must exclude [aria-pressed='true']: ${sel}`)
      assert.match(sel, /:not\(\.is-open\)/, `${file} base .icon-btn:hover must exclude .is-open: ${sel}`)
    }
    if (/^\.btn(?:-ghost)?:hover\b/.test(sel) || /^\.term-root\s+\.convo\s+\.btn-ghost:hover\b/.test(sel)) {
      assert.match(sel, /:not\(\[aria-pressed=['"]true['"]\]\)/, `${file} base .btn/.btn-ghost:hover must exclude [aria-pressed='true']: ${sel}`)
    }
  }
}

console.log('touch-bar-uifix: all tests passed')
