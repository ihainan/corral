import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const read = (rel) => readFileSync(fileURLToPath(new URL(`../src/${rel}`, import.meta.url)), 'utf8')

const TARGET_FILES = [
  'terminal/FilesDialog.tsx',
  'terminal/RemoteDirPickerDialog.tsx',
  'terminal/WorktreePickerDialog.tsx',
  'terminal/changesView.tsx',
  'terminal/dock.tsx',
  'terminal/sessionCard.tsx',
  'terminal/PaneTerminal.tsx',
  'pages/Keys.tsx',
  'pages/OpenPicker.tsx',
  'pages/Hosts.tsx',
  'pages/Admin.tsx',
  'pages/Subscriptions.tsx',
  'pages/AccessTokens.tsx',
]

// 1. Universal rules across all 13 surfaces:
//    - onContextMenu wired
//    - Shift/Ctrl/Meta/Alt modifier bypass present so native browser inspect stays accessible
//    - MenuLayer rendered with cursor point anchoring (DOMRect(clientX, clientY, 0, 0), at="point" / at: 'point', sheet={false} / sheet: false)
for (const rel of TARGET_FILES) {
  const src = read(rel)
  assert.match(src, /onContextMenu=/, `${rel} must wire onContextMenu`)
  assert.match(src, /<MenuLayer\b/, `${rel} must render MenuLayer`)
  assert.match(
    src,
    /\.shiftKey\s*\|\|\s*\w+\.ctrlKey\s*\|\|\s*\w+\.metaKey\s*\|\|\s*\w+\.altKey/,
    `${rel} must allow Shift/Ctrl/Meta/Alt modifier bypass on right-click`,
  )
  assert.match(
    src,
    /new DOMRect\(\w+\.clientX,\s*\w+\.clientY,\s*0,\s*0\)/,
    `${rel} must anchor right-click menu at cursor coordinates`,
  )
  assert.match(
    src,
    /(?:at="point"|at:\s*'point')/,
    `${rel} must pass at="point" (or at: 'point') to MenuLayer`,
  )
  assert.match(
    src,
    /(?:sheet=\{false\}|sheet:\s*false)/,
    `${rel} must keep sheet={false} (or sheet: false) on desktop right-click`,
  )
}

// 2. FilesDialog.tsx: row right-click + background right-click + dir expand/collapse & subfolder creation
{
  const src = read('terminal/FilesDialog.tsx')
  assert.match(src, /at=\{rowMenu\.at\}/, 'FilesDialog row MenuLayer must forward rowMenu.at')
  assert.match(src, /className=\{'files-row'[\s\S]{0,400}onContextMenu=/, 'FilesDialog must wire onContextMenu on .files-row')
  assert.match(src, /className="files-body"[\s\S]{0,200}onContextMenu=/, 'FilesDialog must wire onContextMenu on .files-body')
  assert.match(src, /t\('files\.collapseFolder'/, 'FilesDialog dir context menu must include collapseFolder')
  assert.match(src, /t\('files\.expandFolder'/, 'FilesDialog dir context menu must include expandFolder')
  assert.match(src, /startMkdir\(e\.type === 'dir' \? full : dir\)/, 'FilesDialog dir context menu must create subfolder inside directory')
  for (const key of ['files.newFolder', 'files.upload', 'files.refresh', 'files.showHidden', 'files.cwd', 'files.copyPath']) {
    assert.ok(src.includes(`'${key}'`), `FilesDialog background menu must include ${key}`)
  }
}

// 3. RemoteDirPickerDialog.tsx: folder row + list background context menus
{
  const src = read('terminal/RemoteDirPickerDialog.tsx')
  assert.match(src, /className=\{'dir-picker-list'[\s\S]{0,300}onContextMenu=/, 'RemoteDirPickerDialog must wire onContextMenu on .dir-picker-list')
  assert.match(src, /className=\{'dir-picker-row'[\s\S]{0,400}onContextMenu=/, 'RemoteDirPickerDialog must wire onContextMenu on .dir-picker-row')
  for (const key of ['files.open', 'newAgent.dirPicker.select', 'files.newFolder', 'files.refresh', 'newAgent.dirPicker.showHidden', 'convo.path.copy']) {
    assert.ok(src.includes(`'${key}'`), `RemoteDirPickerDialog context menu must include ${key}`)
  }
}

// 4. WorktreePickerDialog.tsx: worktree row right-click
{
  const src = read('terminal/WorktreePickerDialog.tsx')
  assert.match(src, /wt-picker-row[\s\S]{0,400}onContextMenu=/, 'WorktreePickerDialog must wire onContextMenu on .wt-picker-row')
  assert.ok(src.includes(`'worktree.picker.select'`), 'WorktreePickerDialog must include select action')
  assert.ok(src.includes(`'convo.path.copy'`), 'WorktreePickerDialog must include copy path action')
  assert.match(src, /ctxMenu\.row\.branch/, 'WorktreePickerDialog must offer copy branch when branch is present')
}

// 5. changesView.tsx: tracked file header + untracked file right-click
{
  const src = read('terminal/changesView.tsx')
  assert.match(src, /className="gch-file-head"[\s\S]{0,200}onContextMenu=/, 'changesView must wire onContextMenu on .gch-file-head')
  assert.match(src, /className="gch-ut"[\s\S]{0,250}onContextMenu=/, 'changesView must wire onContextMenu on .gch-ut')
  for (const key of ['gch.open', 'convo.path.reveal', 'gch.viewed.unmarkTitle', 'gch.viewed.mark', 'convo.path.copy']) {
    assert.ok(src.includes(`'${key}'`), `changesView context menu must include ${key}`)
  }
}

// 6. dock.tsx: DockChanges turn scope file header right-click
{
  const src = read('terminal/dock.tsx')
  assert.match(src, /className="gch-file-head"[\s\S]{0,200}onContextMenu=/, 'dock.tsx turn scope must wire onContextMenu on .gch-file-head')
  for (const key of ['gch.open', 'convo.path.reveal', 'convo.path.copy']) {
    assert.ok(src.includes(`'${key}'`), `dock.tsx turn scope context menu must include ${key}`)
  }
}

// 7. sessionCard.tsx: .scard-file changed file right-click
{
  const src = read('terminal/sessionCard.tsx')
  assert.match(src, /className="scard-file"[\s\S]{0,300}onContextMenu=/, 'sessionCard.tsx must wire onContextMenu on .scard-file')
  assert.ok(src.includes(`'card.seeChanges'`), 'sessionCard context menu must include card.seeChanges')
  assert.ok(src.includes(`'convo.path.copy'`), 'sessionCard context menu must include convo.path.copy')
}

// 8. PaneTerminal.tsx: embedded terminal screen right-click (Copy, Paste, Open Terminal)
{
  const src = read('terminal/PaneTerminal.tsx')
  assert.match(src, /className="convo-pty-term"[\s\S]{0,400}onContextMenu=/, 'PaneTerminal must wire onContextMenu on .convo-pty-term')
  for (const key of ['common.copy', 'term.paste', 'term.pasteFailed', 'convo.openTerminal']) {
    assert.ok(src.includes(`'${key}'`), `PaneTerminal context menu must include ${key}`)
  }
  assert.match(src, /canTransmitPaneAction\(leaseRef\.current,\s*'input'\)/, 'PaneTerminal paste must check lease transmit permission')
  const pasteIdx = src.indexOf("label: t('term.paste')")
  const openTermIdx = src.indexOf("label: t('convo.openTerminal')", pasteIdx)
  assert.ok(pasteIdx !== -1 && openTermIdx > pasteIdx, 'PaneTerminal must define term.paste menu item before convo.openTerminal')
  const pasteBlock = src.slice(pasteIdx, openTermIdx)
  assert.match(
    pasteBlock,
    /(?:term|termRef\.current\??)\.paste\(text\)/,
    'PaneTerminal right-click paste must route clipboard text through xterm .paste(text) for bracketed paste support',
  )
  assert.doesNotMatch(
    pasteBlock,
    /sendBytesRef\.current\(\s*text\s*\)/,
    'PaneTerminal right-click paste must not bypass xterm paste by calling sendBytesRef.current(text)',
  )
}

// 9. Keys.tsx: desktop table row + compact row shell right-click
{
  const src = read('pages/Keys.tsx')
  assert.match(src, /data-key-id=\{k\.id\}[\s\S]{0,350}onContextMenu=/, 'Keys.tsx desktop <tr> must wire onContextMenu')
  assert.match(src, /keys-row-shell[\s\S]{0,250}onContextMenu=/, 'Keys.tsx compact .keys-row-shell must wire onContextMenu')
  assert.match(src, /items=\{keyMenu\(ctxMenu\.key\)\}/, 'Keys.tsx MenuLayer must reuse keyMenu')
}

// 10. OpenPicker.tsx: running, herdr, and tmux session rows right-click
{
  const src = read('pages/OpenPicker.tsx')
  assert.match(src, /contextCopyName:/, 'OpenPicker must wire contextCopyName for herdr and tmux session rows')
  assert.match(src, /pick-row-with-menu[\s\S]{0,250}onContextMenu=/, 'OpenPicker must wire onContextMenu on running session rows')
  for (const key of ['hosts.open', 'picker.openAnotherTab', 'common.copy']) {
    assert.ok(src.includes(`'${key}'`), `OpenPicker context menu must include ${key}`)
  }
}

// 11. Hosts.tsx: desktop live sessions, desktop host table rows, compact SessionRow & HostRow
{
  const src = read('pages/Hosts.tsx')
  assert.match(src, /hosts-desk-live-item[\s\S]{0,200}onContextMenu=/, 'Hosts.tsx desktop live session pills must wire onContextMenu')
  assert.match(src, /data-host=\{h\.id\}[\s\S]{0,500}onContextMenu=/, 'Hosts.tsx desktop host table rows must wire onContextMenu')
  const matches = src.match(/onContextMenu=/g) ?? []
  assert.ok(matches.length >= 4, `Hosts.tsx should wire onContextMenu on desktop & compact host/session rows (found ${matches.length})`)
}

// 12. Admin.tsx: desktop user table row + compact user <li className="row">
{
  const src = read('pages/Admin.tsx')
  assert.match(src, /data-user=\{u\.id\}[\s\S]{0,350}onContextMenu=/, 'Admin.tsx desktop user row must wire onContextMenu')
  assert.match(src, /className="row"[\s\S]{0,120}onContextMenu=/, 'Admin.tsx compact user row must wire onContextMenu')
  assert.match(src, /items=\{userMenu\(userCtxMenu\.user\)\.filter\(Boolean\) as MenuItem\[\]\}/, 'Admin.tsx MenuLayer must filter nulls from userMenu')
}

// 13. Subscriptions.tsx: visible SubscriptionCard + hidden rows right-click
{
  const src = read('pages/Subscriptions.tsx')
  assert.match(src, /className=\{'subs-card'[\s\S]{0,200}onContextMenu=\{onContextMenu\}/, 'SubscriptionCard must forward onContextMenu')
  assert.match(src, /className="subs-hidden-row"[\s\S]{0,200}onContextMenu=/, 'Subscriptions.tsx hidden rows must wire onContextMenu')
  for (const key of ['subs.refresh', 'subs.hide', 'subs.show', 'common.copy']) {
    assert.ok(src.includes(`'${key}'`), `Subscriptions context menu must include ${key}`)
  }
}

// 14. AccessTokens.tsx: .tokens-item row right-click
{
  const src = read('pages/AccessTokens.tsx')
  assert.match(src, /className="tokens-item"[\s\S]{0,200}onContextMenu=/, 'AccessTokens.tsx must wire onContextMenu on .tokens-item')
  for (const key of ['tokens.col.prefix', 'tokens.revoke']) {
    assert.ok(src.includes(`'${key}'`), `AccessTokens context menu must include ${key}`)
  }
}

console.log(`test-context-menus-global: PASS (${TARGET_FILES.length} surfaces verified)`)
