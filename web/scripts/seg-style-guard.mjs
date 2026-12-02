// Guard against `.seg` modifier classes that set `flex: none` or `flex: 0 0 auto`
// without overriding `.seg`'s default `width: 100%` to `width: auto`.
// When placed next to flexible text in a horizontal flex row, `flex: none` + `width: 100%`
// reserves the full row width for the segmented control and crushes the sibling text to 0px.

const FLEX_NON_GROWING_RE = /(?:^|;)\s*flex\s*:\s*(?:none|0\s+0\s+auto)\s*(?:!important)?\s*(?:;|$)/i
const WIDTH_AUTO_RE = /(?:^|;)\s*width\s*:\s*auto\s*(?:!important)?\s*(?:;|$)/i

export function collectSegModifierClasses(tsxSources) {
  const mods = new Set()
  for (const src of tsxSources) {
    for (const m of src.matchAll(/['"`]([^'"`\n]*\bseg\b[^'"`\n]*)['"`]/g)) {
      const tokens = m[1].trim().split(/\s+/).filter(Boolean)
      if (!tokens.includes('seg')) continue
      for (const tok of tokens) {
        if (tok !== 'seg' && /^[a-zA-Z][\w-]*$/.test(tok)) mods.add(tok)
      }
    }
  }
  return mods
}

// Parse CSS into flat rule entries `{ selector, body, media }`, handling nested @-rules.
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
          // Skip @keyframes, @font-face, etc.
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
        rules.push({ selector: header, body, media: mediaStack.join(' && ') })
      }
    }
  }

  parseBlock([])
  return rules
}

function subjectOf(singleSelector) {
  // Split by combinators outside parentheses/brackets; take the trailing compound selector.
  let depth = 0
  let lastSplit = -1
  for (let i = 0; i < singleSelector.length; i++) {
    const ch = singleSelector[i]
    if (ch === '(' || ch === '[') depth++
    else if (ch === ')' || ch === ']') depth = Math.max(0, depth - 1)
    else if (depth === 0 && /[\s>+~]/.test(ch)) lastSplit = i
  }
  return singleSelector.slice(lastSplit + 1).trim()
}

function classesInCompound(compound) {
  // Ignore pseudo-classes/elements like :has(.seg) when reading subject classes.
  const base = compound.replace(/::?[\w-]+(?:\([^)]*\))?/g, '')
  const out = []
  for (const m of base.matchAll(/\.([a-zA-Z][\w-]*)/g)) out.push(m[1])
  return out
}

function isUnqualifiedSelectorFor(singleSelector, cls) {
  const norm = singleSelector.trim().replace(/\s+/g, ' ')
  return norm === `.${cls}` || norm === `.seg.${cls}` || norm === `.${cls}.seg`
}

export function checkSegFlexRules(cssFiles, tsxSources = []) {
  const knownMods = collectSegModifierClasses(tsxSources)
  const baseWidthAutoByClass = new Set()
  const baseWidthAutoBySelector = new Set()
  const flexRules = []

  for (const { name, content } of cssFiles) {
    for (const rule of parseCssRules(content)) {
      const hasFlex = FLEX_NON_GROWING_RE.test(rule.body)
      const hasWidthAuto = WIDTH_AUTO_RE.test(rule.body)
      const isTopLevel = rule.media === ''

      for (const rawSel of rule.selector.split(',')) {
        const sel = rawSel.trim()
        if (!sel) continue
        const subject = subjectOf(sel)
        const classes = classesInCompound(subject)
        if (!classes.length) continue

        const segMods = classes.filter(
          (c) => c !== 'seg' && (classes.includes('seg') || knownMods.has(c) || c.endsWith('-seg')),
        )
        if (!segMods.length) continue

        const normSel = sel.replace(/\s+/g, ' ')
        if (isTopLevel && hasWidthAuto) {
          baseWidthAutoBySelector.add(normSel)
          for (const c of segMods) {
            if (isUnqualifiedSelectorFor(sel, c)) baseWidthAutoByClass.add(c)
          }
        }
        if (hasFlex) {
          flexRules.push({ name, sel, normSel, segMods, hasWidthAuto, media: rule.media })
        }
      }
    }
  }

  const failures = []
  for (const r of flexRules) {
    if (r.hasWidthAuto) continue
    if (!r.media && baseWidthAutoBySelector.has(r.normSel)) continue
    const covered = r.segMods.every((c) => baseWidthAutoByClass.has(c))
    if (!covered) {
      const ctx = r.media ? ` (in ${r.media})` : ''
      failures.push(
        `${r.name}: ${r.sel}${ctx} sets flex: none / 0 0 auto on a .seg modifier without width: auto`,
      )
    }
  }
  return failures
}
