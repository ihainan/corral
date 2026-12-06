import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

// Guard against sticky dialog footers overlapping the last form row or leaving
// a stray empty band below the footer.
//
// Root cause that regressed across every shared `.dialog` with `.dialog-actions`:
// `.dialog` had `padding-bottom: 20px` (or `20px + safe-area-inset-bottom` in
// sheet mode) while `.dialog-actions:last-child` used `position: sticky;
// bottom: 0; margin-bottom: -20px` (or `-20px - safe-area-inset-bottom`).
// Because CSS sticky clamping constrains the sticky border box inside its
// containing block's content box, a negative `margin-bottom` pulls the footer
// upward by the exact bottom padding amount — covering the bottom of the last
// field and exposing `.dialog`'s bottom padding as a blank band underneath.

const appCss = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
const terminalCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

function parseCssRules(cssText) {
  const text = cssText.replace(/\/\*[\s\S]*?\*\//g, '')
  const rules = []
  let i = 0
  const len = text.length

  function parseBlock(mediaStack) {
    while (i < len) {
      while (i < len && /\s/.test(text[i])) i++
      if (i >= len) break
      if (text[i] === '}') {
        i++
        return
      }
      const start = i
      while (i < len && text[i] !== '{' && text[i] !== '}' && text[i] !== ';') i++
      if (i >= len) break
      if (text[i] === ';') {
        i++
        continue
      }
      if (text[i] === '}') {
        i++
        return
      }
      const header = text.slice(start, i).trim()
      i++ // skip '{'
      if (header.startsWith('@')) {
        if (/^@(?:media|supports|container|layer)\b/i.test(header)) {
          parseBlock([...mediaStack, header])
        } else {
          let depth = 1
          while (i < len && depth > 0) {
            if (text[i] === '{') depth++
            else if (text[i] === '}') depth--
            i++
          }
        }
      } else {
        const bodyStart = i
        let depth = 1
        while (i < len && depth > 0) {
          if (text[i] === '{') depth++
          else if (text[i] === '}') depth--
          if (depth > 0) i++
        }
        const body = text.slice(bodyStart, i).trim()
        i++ // skip '}'
        const decls = new Map()
        for (const raw of body.split(';')) {
          const idx = raw.indexOf(':')
          if (idx < 0) continue
          const prop = raw.slice(0, idx).trim().toLowerCase()
          const val = raw.slice(idx + 1).trim()
          if (prop) decls.set(prop, val)
        }
        rules.push({
          selectors: header.split(',').map((s) => s.trim().replace(/\s+/g, ' ')).filter(Boolean),
          body,
          decls,
          media: mediaStack.join(' && '),
        })
      }
    }
  }

  parseBlock([])
  return rules
}

function isNegativeCssLength(val) {
  if (!val) return false
  // Direct negative length or calc starting with a negative term, e.g. `-20px` or `calc(-20px - ...)`
  return /(?:^|[\s(])-\d*\.?\d+(?:px|rem|em|vh|dvh|%|vw)\b/i.test(val)
}

function hasNegativeBottomMargin(decls) {
  if (isNegativeCssLength(decls.get('margin-bottom'))) return `margin-bottom: ${decls.get('margin-bottom')}`
  if (isNegativeCssLength(decls.get('margin-block-end'))) return `margin-block-end: ${decls.get('margin-block-end')}`
  const block = decls.get('margin-block')
  if (block) {
    const parts = splitCssValues(block)
    const bottom = parts.length >= 2 ? parts[1] : parts[0]
    if (isNegativeCssLength(bottom)) return `margin-block: ${block}`
  }
  const margin = decls.get('margin')
  if (margin) {
    const parts = splitCssValues(margin)
    const bottom = parts.length >= 3 ? parts[2] : parts[0]
    if (isNegativeCssLength(bottom)) return `margin: ${margin}`
  }
  return null
}

function splitCssValues(val) {
  const out = []
  let cur = ''
  let depth = 0
  for (const ch of val.trim()) {
    if (ch === '(') depth++
    else if (ch === ')') depth = Math.max(0, depth - 1)
    if (depth === 0 && /\s/.test(ch)) {
      if (cur) {
        out.push(cur)
        cur = ''
      }
    } else {
      cur += ch
    }
  }
  if (cur) out.push(cur)
  return out
}

const appRules = parseCssRules(appCss)
const termRules = parseCssRules(terminalCss)

const DIRECT_ACT = '.dialog:not(.dlg):not(.files-dialog) > .dialog-actions:last-child'
const FORM_ACT = '.dialog:not(.dlg):not(.files-dialog) > form:last-child > .dialog-actions:last-child'
const DIRECT_HAS = '.dialog:not(.dlg):not(.files-dialog):has(> .dialog-actions:last-child)'
const FORM_HAS = '.dialog:not(.dlg):not(.files-dialog):has(> form:last-child > .dialog-actions:last-child)'

// 1. Base `.dialog` must scroll vertically and fit viewport + safe areas.
{
  const dialogRules = appRules.filter((r) => r.media === '' && r.selectors.includes('.dialog'))
  assert.ok(dialogRules.some((r) => r.decls.get('overflow-y') === 'auto'), '.dialog must allow vertical scrolling (overflow-y: auto)')
  assert.ok(
    dialogRules.some((r) => {
      const mh = r.decls.get('max-height') ?? ''
      return mh.includes('var(--vv-h, 100dvh)') && mh.includes('env(safe-area-inset-top, 0px)') && mh.includes('env(safe-area-inset-bottom, 0px)')
    }),
    '.dialog must bound max-height to --vv-h and top/bottom safe areas',
  )
  const sheetDialogMaxH = appRules.filter(
    (r) => r.media.includes('max-width: 520px') && r.selectors.some((s) => s === '.sheet-mode .dialog' || s === '.overlay.sheet-mode > .dialog'),
  )
  assert.ok(
    sheetDialogMaxH.some((r) => {
      const mh = r.decls.get('max-height') ?? ''
      return mh.includes('var(--vv-h, 100dvh)') && mh.includes('env(safe-area-inset-top, 0px)')
    }),
    'sheet-mode .dialog must bound max-height to --vv-h and safe-area-inset-top',
  )
}

// 2. Shared sticky footer rule exists, pins to bottom: 0, does not shrink, and has no negative bottom margin.
{
  const stickyRule = appRules.find(
    (r) => r.media === '' && r.selectors.includes(DIRECT_ACT) && r.selectors.includes(FORM_ACT),
  )
  assert.ok(stickyRule, 'expected shared sticky .dialog-actions:last-child rule for direct and form-wrapped actions')
  assert.equal(stickyRule.decls.get('position'), 'sticky', 'shared dialog footer must be position: sticky')
  assert.equal(stickyRule.decls.get('bottom'), '0', 'shared dialog footer must pin at bottom: 0')
  assert.ok(
    stickyRule.decls.get('flex-shrink') === '0' || stickyRule.decls.get('flex') === 'none',
    'shared dialog footer must not shrink in flex column layout',
  )
  assert.equal(hasNegativeBottomMargin(stickyRule.decls), null, 'shared sticky dialog footer must not use negative bottom margin')
  const pad = stickyRule.decls.get('padding') ?? ''
  const padBottom = stickyRule.decls.get('padding-bottom') ?? splitCssValues(pad)[2] ?? ''
  assert.ok(parseFloat(padBottom) >= 16, `shared sticky dialog footer must supply its own bottom padding, got "${padBottom}"`)
}

// 3. No rule targeting `.dialog-actions` or any sticky-bottom bar in either stylesheet uses negative bottom margin.
{
  for (const [file, rules] of [
    ['app.css', appRules],
    ['terminal.css', termRules],
  ]) {
    for (const r of rules) {
      const neg = hasNegativeBottomMargin(r.decls)
      if (!neg) continue
      const targetsDialogActions = r.selectors.some((s) => s.includes('.dialog-actions'))
      assert.equal(
        targetsDialogActions,
        false,
        `${file}: ${r.selectors.join(', ')}${r.media ? ` (${r.media})` : ''} must not set negative bottom margin (${neg})`,
      )
      const isStickyBottom = r.decls.get('position') === 'sticky' && r.decls.has('bottom')
      assert.equal(
        isStickyBottom,
        false,
        `${file}: sticky-bottom rule ${r.selectors.join(', ')} must not combine position: sticky + bottom with ${neg}`,
      )
    }
  }
}

// 4. `.dialog` removes its own padding-bottom whenever it hosts a sticky `.dialog-actions:last-child`
//    (desktop/tablet base, phone sheet mode, and phone sheet mode with soft keyboard open).
{
  const baseZero = appRules.find(
    (r) => r.media === '' && r.selectors.includes(DIRECT_HAS) && r.selectors.includes(FORM_HAS),
  )
  assert.ok(baseZero, 'expected base .dialog:has(... .dialog-actions:last-child) rule')
  assert.equal(baseZero.decls.get('padding-bottom'), '0', 'base .dialog with sticky footer must set padding-bottom: 0')

  const sheetRules = appRules.filter((r) => r.media.includes('max-width: 520px'))

  const sheetZero = sheetRules.find(
    (r) =>
      r.selectors.includes(`.overlay.sheet-mode > ${DIRECT_HAS}`) &&
      r.selectors.includes(`.overlay.sheet-mode > ${FORM_HAS}`),
  )
  assert.ok(sheetZero, 'expected sheet-mode .dialog:has(... .dialog-actions:last-child) rule')
  assert.equal(sheetZero.decls.get('padding-bottom'), '0', 'sheet-mode .dialog with sticky footer must set padding-bottom: 0')

  const sheetKbZero = sheetRules.find(
    (r) =>
      r.selectors.includes(`:where(html.kb-open) .overlay.sheet-mode > ${DIRECT_HAS}`) &&
      r.selectors.includes(`:where(html.kb-open) .overlay.sheet-mode > ${FORM_HAS}`),
  )
  assert.ok(sheetKbZero, 'expected kb-open sheet-mode .dialog:has(... .dialog-actions:last-child) rule')
  assert.equal(sheetKbZero.decls.get('padding-bottom'), '0', 'kb-open sheet-mode .dialog with sticky footer must set padding-bottom: 0')

  const sheetFooter = sheetRules.find(
    (r) =>
      r.selectors.includes(`.overlay.sheet-mode > ${DIRECT_ACT}`) &&
      r.selectors.includes(`.overlay.sheet-mode > ${FORM_ACT}`),
  )
  assert.ok(sheetFooter, 'expected sheet-mode sticky .dialog-actions rule')
  assert.ok(
    (sheetFooter.decls.get('padding-bottom') ?? '').includes('env(safe-area-inset-bottom, 0px)'),
    'sheet-mode sticky footer must include safe-area-inset-bottom in its padding-bottom',
  )
  assert.equal(hasNegativeBottomMargin(sheetFooter.decls), null, 'sheet-mode sticky footer must not use negative bottom margin')

  const sheetKbFooter = sheetRules.find(
    (r) =>
      r.selectors.includes(`:where(html.kb-open) .overlay.sheet-mode > ${DIRECT_ACT}`) &&
      r.selectors.includes(`:where(html.kb-open) .overlay.sheet-mode > ${FORM_ACT}`),
  )
  assert.ok(sheetKbFooter, 'expected kb-open sheet-mode sticky .dialog-actions rule')
  assert.equal(sheetKbFooter.decls.get('padding-bottom'), '20px', 'kb-open sheet-mode sticky footer must reset padding-bottom to 20px')
  assert.equal(hasNegativeBottomMargin(sheetKbFooter.decls), null, 'kb-open sheet-mode sticky footer must not use negative bottom margin')
}

console.log('dialog-footer: all guard checks passed')
