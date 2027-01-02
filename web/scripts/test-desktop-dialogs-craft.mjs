import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const readRel = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

const uiSrc = readRel('../src/components/ui.tsx')
const endConfirmSrc = readRel('../src/terminal/EndSessionConfirm.tsx')
const speechNoticeSrc = readRel('../src/speech/NoticeDialog.tsx')
const llmConnSrc = readRel('../src/components/LlmConnectionDialog.tsx')
const appCss = readRel('../src/styles/app.css')
const termCss = readRel('../src/styles/terminal.css')

// 1. Confirm & compact confirmation dialogs hide the redundant corner close button,
//    use compact layout (is-confirm), and omit cartoon pastel icon tiles.
{
  const confirmStart = uiSrc.indexOf('export function Confirm(')
  const alertStart = uiSrc.indexOf('export function Alert(')
  assert.ok(confirmStart >= 0 && alertStart > confirmStart, 'Confirm definition found in ui.tsx')
  const confirmBlock = uiSrc.slice(confirmStart, alertStart)
  assert.match(confirmBlock, /<Dialog\b[^>]*\bhideClose\b[^>]*\bcompact\b/, 'Confirm must pass hideClose and compact to Dialog')
  assert.doesNotMatch(confirmBlock, /<TriangleAlert\b|<CircleHelp\b/, 'Confirm must not render TriangleAlert or CircleHelp icon tiles')
  assert.doesNotMatch(confirmBlock, /\bicon=|\btone=/, 'Confirm must not pass icon or tone props to Dialog')

  assert.match(uiSrc, /hideClose\?: boolean/, 'Dialog accepts hideClose prop')
  assert.match(uiSrc, /compact\?: boolean/, 'Dialog accepts compact prop')
  assert.match(uiSrc, /props\.compact \? ' is-confirm' : ''/, 'Dialog applies is-confirm class when compact')
  assert.match(uiSrc, /\{!props\.hideClose && \(\s*<button[^>]*className="icon-btn dialog-x"/, 'Dialog only renders corner close button when !hideClose')
  assert.match(uiSrc, /className="icon-btn dialog-x"[\s\S]*?<X size=\{15\} \/>/, 'Dialog corner close uses crisp 15px X glyph')
  assert.match(uiSrc, /className="icon-btn dlg-close"[\s\S]*?<X size=\{15\} \/>/, 'DialogHead close uses crisp 15px X glyph')

  assert.match(endConfirmSrc, /<Dialog[\s\S]*?\bhideClose\b[\s\S]*?\bcompact\b/, 'EndSessionConfirm passes hideClose and compact')
  assert.doesNotMatch(endConfirmSrc, /TriangleAlert|\bicon=|\btone=/, 'EndSessionConfirm omits pastel warning tile')

  assert.match(speechNoticeSrc, /<Dialog[\s\S]*?\bhideClose\b[\s\S]*?\bcompact\b/, 'SpeechNoticeDialog passes hideClose and compact')
  assert.doesNotMatch(speechNoticeSrc, /<Mic\b|\bicon=|btn-ghost/, 'SpeechNoticeDialog omits icon tile and uses standard cancel button')

  const llmHeadMatch = /<DialogHead\b[\s\S]*?\n\s*\/>/.exec(llmConnSrc)
  assert.ok(llmHeadMatch, 'LlmConnectionDialog renders DialogHead')
  assert.doesNotMatch(llmHeadMatch[0], /\btile\b/, 'LlmConnectionDialog omits tile prop on DialogHead')
}

// 2. .dialog has explicit 1px solid border, var(--shadow-dialog), and unified
//    var(--fs-h3) / var(--lh-h3) title sizing across all three heading rules.
{
  assert.match(appCss, /--shadow-dialog:\s*0 0 0 1px rgba\(/, 'light --shadow-dialog token defined')
  assert.match(termCss, /html\.term-dark \.overlay[\s\S]*?--shadow-dialog:\s*0 0 0 1px rgba\(/, 'term-dark --shadow-dialog token defined')
  assert.match(
    appCss,
    /\.dialog\s*\{[^}]*border:\s*1px solid var\(--line\);[^}]*box-shadow:\s*var\(--shadow-dialog\);/,
    '.dialog has explicit 1px solid border and var(--shadow-dialog)',
  )
  const baseDialogMatches = [...appCss.matchAll(/(?:^|\n)\.dialog\s*\{([^}]*)\}/g)]
  assert.ok(baseDialogMatches.length > 0, 'base .dialog rule exists')
  for (const m of baseDialogMatches) {
    assert.doesNotMatch(
      m[1],
      /animation:\s*pop\b/,
      'base .dialog must not apply a scale animation (animation: pop)',
    )
  }
  assert.match(
    appCss,
    /@media not all and \(any-pointer:\s*coarse\)\s*\{\s*\.dialog\s*>\s*\.dialog-x,\s*\.dlg-close\s*\{[^}]*\}\s*\.dialog :where\(\.btn:[^\n]*:not\(\.picture-step\)\)/,
    'compact desktop dialog controls use @media not all and (any-pointer: coarse) and exclude .picture-step',
  )
  assert.match(
    termCss,
    /@media not all and \(any-pointer:\s*coarse\)\s*\{\s*\.dir-picker-tool\s*\{/,
    'compact desktop .dir-picker-tool uses @media not all and (any-pointer: coarse)',
  )
  assert.match(
    appCss,
    /\.dialog h2\s*\{[^}]*font-size:\s*var\(--fs-h3\);\s*line-height:\s*var\(--lh-h3\);/,
    '.dialog h2 uses unified --fs-h3 / --lh-h3',
  )
  assert.match(
    appCss,
    /\.dialog \.dialog-head h2\s*\{[^}]*font-size:\s*var\(--fs-h3\);\s*line-height:\s*var\(--lh-h3\);/,
    '.dialog .dialog-head h2 uses unified --fs-h3 / --lh-h3',
  )
  assert.match(
    appCss,
    /\.dialog \.dlg-title\s*\{[^}]*font-size:\s*var\(--fs-h3\);\s*line-height:\s*var\(--lh-h3\);/,
    '.dialog .dlg-title uses unified --fs-h3 / --lh-h3',
  )
}

// 3. .dialog-icon and .dlg-icon.is-tile have background: none (zero 36x36 pastel tiles).
{
  assert.match(
    appCss,
    /\.dialog-icon\s*\{[^}]*background:\s*none;/,
    '.dialog-icon uses background: none',
  )
  assert.doesNotMatch(
    appCss,
    /\.dialog-icon\s*\{[^}]*width:\s*36px/,
    '.dialog-icon must not render a 36x36 tile box',
  )
  assert.match(
    appCss,
    /\.dialog-icon\.is-danger\s*\{[^}]*background:\s*none;/,
    '.dialog-icon.is-danger uses background: none',
  )
  assert.match(
    appCss,
    /\.dialog-icon\.is-warn\s*\{[^}]*background:\s*none;/,
    '.dialog-icon.is-warn uses background: none',
  )
  assert.match(
    appCss,
    /\.dlg-icon\.is-tile\s*\{[^}]*background:\s*none;/,
    '.dlg-icon.is-tile is neutralized to background: none',
  )
  assert.doesNotMatch(
    appCss,
    /\.dlg-icon\.is-tile\s*\{[^}]*width:\s*36px/,
    '.dlg-icon.is-tile must not render a 36x36 tile box',
  )
}

// 4. .dialog.is-confirm has max-width: 360px on desktop and transparent border-top-color on sticky footer.
{
  assert.match(
    appCss,
    /@media \(min-width:\s*520\.02px\)\s*\{[^}]*\.dialog\.is-confirm\s*\{[^}]*max-width:\s*360px;/,
    '.dialog.is-confirm sets max-width: 360px on desktop',
  )
  assert.match(
    appCss,
    /\.dialog\.is-confirm:not\(\.dlg\):not\(\.files-dialog\)\s*>\s*\.dialog-actions:last-child,[\s\S]*?border-top-color:\s*transparent;/,
    '.dialog.is-confirm sticky footer uses transparent border-top-color',
  )
}

// 5. .dialog .btn-danger has tactile gradient & inset highlight matching .btn-primary.
{
  const dangerMatch = /\.dialog \.btn-danger\s*\{([^}]*)\}/.exec(appCss)
  assert.ok(dangerMatch, '.dialog .btn-danger rule exists')
  const dangerBody = dangerMatch[1]
  assert.match(dangerBody, /background-image:\s*linear-gradient\(180deg,/, '.dialog .btn-danger has tactile 180deg gradient')
  assert.match(dangerBody, /box-shadow:\s*inset 0 1px 0 rgba\(255,\s*255,\s*255,/, '.dialog .btn-danger has top inset bevel highlight')
  assert.match(dangerBody, /border-color:\s*color-mix\(/, '.dialog .btn-danger has deepened border-color')
  assert.match(
    appCss,
    /\.dialog \.btn-danger:focus-visible\s*\{[^}]*box-shadow:[^;]*var\(--focus\);/,
    '.dialog .btn-danger:focus-visible preserves var(--focus) ring',
  )
  assert.match(
    appCss,
    /\.dialog \.btn-danger:active:focus-visible\s*\{[^}]*box-shadow:[^;]*var\(--focus\);/,
    '.dialog .btn-danger:active:focus-visible preserves var(--focus) ring',
  )
  assert.match(
    appCss,
    /:where\(:root\[data-theme='dark'\],\s*html\.term-dark \.overlay\) \.dialog \.btn:not\(\.btn-primary\)[^\{]*\{\s*background:\s*var\(--bg-control\);/,
    'dark-mode secondary dialog buttons elevate with var(--bg-control)',
  )
  assert.match(
    termCss,
    /html\.term-dark \.overlay[\s\S]*?--bg-control:\s*#/,
    'html.term-dark .overlay defines dark --bg-control token',
  )
}

// 6. Alert box and picker dialog widths & craft checks.
{
  assert.match(
    appCss,
    /\.alert-box\s*\{[^}]*width:\s*min\(340px,\s*calc\(100vw - 32px\)\);[^}]*border:\s*1px solid var\(--line\);[^}]*box-shadow:\s*var\(--shadow-dialog\);/,
    '.alert-box has 340px width, 1px solid border, and --shadow-dialog',
  )
  assert.match(appCss, /\.alert-icon\s*\{\s*width:\s*36px;\s*height:\s*36px;/, '.alert-icon matches 36px BrandMark')
  assert.match(termCss, /\.dialog\.dir-picker-dialog\s*\{\s*width:\s*min\(540px,\s*100%\);\s*max-width:\s*540px;\s*\}/, '.dialog.dir-picker-dialog overrides 420px max-width')
  assert.match(termCss, /\.dialog\.wt-picker-dialog\s*\{\s*width:\s*min\(500px,\s*100%\);\s*max-width:\s*500px;\s*\}/, '.dialog.wt-picker-dialog overrides 420px max-width')
}

console.log('desktop-dialogs-craft: all checks passed')
