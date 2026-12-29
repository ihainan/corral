import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { inflateSync } from 'node:zlib'
import ts from 'typescript-api'

const relPath = (rel) => fileURLToPath(new URL(rel, import.meta.url))
const readText = (rel) => readFileSync(relPath(rel), 'utf8')
const readBuf = (rel) => readFileSync(relPath(rel))

const normPath = (d) => d.replace(/\s+/g, ' ').trim()

function extractAllPaths(svg) {
  return [...svg.matchAll(/<path\b([^>]*)>/g)].map((m) => {
    const attrs = m[1]
    const get = (name) => {
      const am = attrs.match(new RegExp(`\\b${name}="([^"]*)"`))
      return am ? am[1] : undefined
    }
    return {
      fill: get('fill'),
      fillRule: get('fill-rule'),
      d: get('d') ? normPath(get('d')) : undefined,
    }
  })
}

function paethPredictor(a, b, c) {
  const p = a + b - c
  const pa = Math.abs(p - a)
  const pb = Math.abs(p - b)
  const pc = Math.abs(p - c)
  if (pa <= pb && pa <= pc) return a
  if (pb <= pc) return b
  return c
}

function decodePng(rel) {
  const buf = readBuf(rel)
  const sig = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])
  assert.ok(buf.length >= 33, `${rel}: PNG buffer too short`)
  assert.ok(buf.subarray(0, 8).equals(sig), `${rel}: invalid PNG signature`)

  let width = 0
  let height = 0
  let bitDepth = 0
  let colorType = 0
  const idatChunks = []
  let offset = 8
  while (offset + 12 <= buf.length) {
    const length = buf.readUInt32BE(offset)
    const type = buf.subarray(offset + 4, offset + 8).toString('ascii')
    const dataStart = offset + 8
    const dataEnd = dataStart + length
    assert.ok(dataEnd + 4 <= buf.length, `${rel}: truncated chunk ${type}`)
    if (type === 'IHDR') {
      width = buf.readUInt32BE(dataStart)
      height = buf.readUInt32BE(dataStart + 4)
      bitDepth = buf[dataStart + 8]
      colorType = buf[dataStart + 9]
    } else if (type === 'IDAT') {
      idatChunks.push(buf.subarray(dataStart, dataEnd))
    } else if (type === 'IEND') {
      break
    }
    offset = dataEnd + 4
  }

  assert.ok(width > 0 && height > 0, `${rel}: missing IHDR`)
  assert.equal(bitDepth, 8, `${rel}: expected 8-bit PNG, got ${bitDepth}`)
  assert.ok(colorType === 2 || colorType === 6, `${rel}: expected RGB(2) or RGBA(6), got colorType=${colorType}`)

  const bpp = colorType === 6 ? 4 : 3
  const stride = width * bpp
  const raw = inflateSync(Buffer.concat(idatChunks))
  assert.equal(raw.length, height * (stride + 1), `${rel}: unexpected inflated byte length`)

  const rgba = new Uint8Array(width * height * 4)
  const prev = new Uint8Array(stride)
  const cur = new Uint8Array(stride)

  for (let y = 0; y < height; y++) {
    const rowOff = y * (stride + 1)
    const filter = raw[rowOff]
    for (let i = 0; i < stride; i++) {
      const x = raw[rowOff + 1 + i]
      const a = i >= bpp ? cur[i - bpp] : 0
      const b = prev[i]
      const c = i >= bpp ? prev[i - bpp] : 0
      let v
      if (filter === 0) v = x
      else if (filter === 1) v = (x + a) & 0xff
      else if (filter === 2) v = (x + b) & 0xff
      else if (filter === 3) v = (x + ((a + b) >> 1)) & 0xff
      else if (filter === 4) v = (x + paethPredictor(a, b, c)) & 0xff
      else throw new Error(`${rel}: unsupported PNG filter ${filter} on row ${y}`)
      cur[i] = v
    }
    for (let px = 0; px < width; px++) {
      const si = px * bpp
      const di = (y * width + px) * 4
      rgba[di] = cur[si]
      rgba[di + 1] = cur[si + 1]
      rgba[di + 2] = cur[si + 2]
      rgba[di + 3] = bpp === 4 ? cur[si + 3] : 255
    }
    prev.set(cur)
  }

  const pixelAt = (x, y) => {
    const i = (y * width + x) * 4
    return { r: rgba[i], g: rgba[i + 1], b: rgba[i + 2], a: rgba[i + 3] }
  }

  return { width, height, rgba, pixelAt }
}

const nearRgb = (p, r, g, b, tol) =>
  Math.abs(p.r - r) <= tol && Math.abs(p.g - g) <= tol && Math.abs(p.b - b) <= tol

// 1. All brand SVGs and icon assets must exist.
const requiredBrandFiles = [
  '../../docs/brand/corral.svg',
  '../../docs/brand/corral-small.svg',
  '../../docs/brand/corral-lockup.svg',
  '../../docs/brand/corral-lockup-dark.svg',
]
const requiredIconFiles = [
  '../public/icons/icon.svg',
  '../public/icons/favicon-32.png',
  '../public/icons/apple-touch-icon.png',
  '../public/icons/icon-192.png',
  '../public/icons/icon-512.png',
  '../public/icons/maskable-512.png',
]
for (const f of [...requiredBrandFiles, ...requiredIconFiles]) {
  assert.ok(existsSync(relPath(f)), `missing required brand asset: ${f}`)
}

// 2. Verify docs/brand/*.svg and web/public/icons/icon.svg structure, optical CSS rules & colors.
const corralSvg = readText('../../docs/brand/corral.svg')
const corralSmallSvg = readText('../../docs/brand/corral-small.svg')
const lockupLightSvg = readText('../../docs/brand/corral-lockup.svg')
const lockupDarkSvg = readText('../../docs/brand/corral-lockup-dark.svg')
const iconSvg = readText('../public/icons/icon.svg')

// All 4 docs/brand/*.svg must be frameless (no <rect background plates).
for (const [name, svg] of [
  ['docs/brand/corral.svg', corralSvg],
  ['docs/brand/corral-small.svg', corralSmallSvg],
  ['docs/brand/corral-lockup.svg', lockupLightSvg],
  ['docs/brand/corral-lockup-dark.svg', lockupDarkSvg],
]) {
  assert.ok(!svg.includes('<rect'), `${name} must not contain any <rect background box`)
}

// Standalone marks: explicit white muzzle + charcoal silhouette + brand blue ribbon.
const ribbonColors = ['#204588', '#3769C4', '#3264BE', '#2754A6']
const corralPaths = extractAllPaths(corralSvg)
assert.equal(corralPaths.length, 6, 'docs/brand/corral.svg must have white muzzle, charcoal coat, and blue ribbon')
assert.equal(corralPaths[0].fill, '#FFFFFF')
assert.equal(corralPaths[1].fill, '#16181D')
assert.equal(corralPaths[1].fillRule, 'evenodd')
assert.deepEqual(corralPaths.slice(2).map(p => p.fill), ribbonColors)

const corralSmallPaths = extractAllPaths(corralSmallSvg)
assert.equal(corralSmallPaths.length, 6, 'docs/brand/corral-small.svg must have white muzzle, charcoal coat, and blue ribbon')
assert.equal(corralSmallPaths[0].fill, '#FFFFFF')
assert.equal(corralSmallPaths[1].fill, '#16181D')
assert.equal(corralSmallPaths[1].fillRule, 'evenodd')
assert.ok(corralSmallPaths[1].d.startsWith('M 76 453 C 82 356 112 262 160 195'), 'corral-small.svg must use smoothed back-neck curve')
assert.ok(corralSmallPaths[1].d.includes('252 146') && corralSmallPaths[1].d.includes('M 272 120'), 'corral-small.svg must keep widened ear separation')
assert.ok(corralSmallPaths[1].d.includes('a 15 15 0 1 0 -30 0'), 'corral-small.svg must use r=15 optical eye')
assert.deepEqual(corralSmallPaths.slice(2).map(p => p.fill), ribbonColors)

// Horizontal lockups: light & dark frameless styling, exact wordmark kerning, and dark stroke layer without eye circle.
for (const [name, svg] of [
  ['corral-lockup.svg', lockupLightSvg],
  ['corral-lockup-dark.svg', lockupDarkSvg],
]) {
  assert.ok(svg.includes('viewBox="0 0 466 148"'), `${name}: must use viewBox="0 0 466 148"`)
  assert.ok(svg.includes('transform="translate(-4 -12) scale(0.345)"'), `${name}: must use calibrated dog transform`)
  assert.ok(svg.includes('transform="translate(159 36.2) scale(0.80)"'), `${name}: must use calibrated wordmark transform`)
  assert.ok(svg.includes('M 355 4 H 373 V 102 H 355 Z'), `${name}: letter l must align top to y=4 with tightened kerning`)
  assert.ok(!svg.includes('M 360 2 H 378'), `${name}: old unaligned letter l path must be replaced`)
  assert.ok(svg.includes('M 323 40 V 32 H 341 V 102'), `${name}: letter a must use tightened kerning`)
}

assert.ok(lockupLightSvg.includes('fill="#FFFFFF"'), 'corral-lockup.svg must include explicit #FFFFFF muzzle fill')
assert.ok(lockupLightSvg.includes('fill="#16181D" fill-rule="evenodd"'), 'corral-lockup.svg must use #16181D coat and wordmark')
assert.ok(lockupLightSvg.includes('fill="#3264BE"'), 'corral-lockup.svg must use #3264BE ribbon')

const darkOutline = lockupDarkSvg.match(/<path fill="#FFFFFF" stroke="#DCE6F5" stroke-width="18" stroke-linejoin="round" d="([^"]+)"/)
assert.ok(darkOutline, 'dark lockup must outline the dog')
assert.ok(!darkOutline[1].includes('a 10 10'), 'outline must not stroke the eye')
assert.ok(lockupDarkSvg.includes('fill="#FFFFFF"'), 'corral-lockup-dark.svg must have #FFFFFF muzzle fill')
assert.ok(lockupDarkSvg.includes('fill="#161E2E" fill-rule="evenodd"'), 'corral-lockup-dark.svg must have #161E2E coat')
assert.ok(lockupDarkSvg.includes('fill="#5988DE"'), 'corral-lockup-dark.svg must have #5988DE ribbon')
assert.ok(lockupDarkSvg.includes('fill="#F0F6FC" fill-rule="evenodd"'), 'corral-lockup-dark.svg must have #F0F6FC wordmark')

// icon.svg: pure #FFFFFF plate, clipPath, bottom-bleed transform, charcoal coat/border, #3264BE ribbon, precise @media (max-width: 32px).
assert.ok(!iconSvg.includes('.night'), 'icon.svg must not contain .night dark sticker branch')
assert.ok(!iconSvg.includes('prefers-color-scheme: dark'), 'icon.svg must not contain prefers-color-scheme: dark branch')

const styleMatch = iconSvg.match(/<style>([\s\S]*?)<\/style>/)
assert.ok(styleMatch, 'icon.svg must include a <style> block')
const styleCss = styleMatch[1]
const mediaMatch = styleCss.match(/@media\s*\(\s*max-width:\s*32px\s*\)\s*\{([\s\S]*?)\}\s*$/)
assert.ok(mediaMatch, 'icon.svg <style> must declare @media (max-width: 32px) block')
const baseCss = styleCss.slice(0, mediaMatch.index)
const mediaCss = mediaMatch[1]
assert.match(baseCss, /\.small\s*\{\s*display:\s*none\s*;?\s*\}/, 'default style must hide .small')
assert.doesNotMatch(baseCss, /\.regular\s*\{\s*display:\s*none/, 'default style must not hide .regular')
assert.match(mediaCss, /\.regular\s*\{\s*display:\s*none\s*;?\s*\}/, '@media (max-width: 32px) must hide .regular')
assert.match(mediaCss, /\.small\s*\{\s*display:\s*inline\s*;?\s*\}/, '@media (max-width: 32px) must show .small inline')

assert.ok(iconSvg.includes('<clipPath id="corral-squircle">'), 'icon.svg must define clipPath#corral-squircle')
assert.ok(iconSvg.includes('clip-path="url(#corral-squircle)"'), 'icon.svg must clip content to rounded squircle')
assert.ok(iconSvg.includes('<rect width="512" height="512" rx="112" fill="#FFFFFF"/>'), 'icon.svg must use pure #FFFFFF rounded plate')
assert.ok(
  iconSvg.includes('<rect class="regular" x="6" y="6" width="500" height="500" rx="106" fill="none" stroke="#16181D" stroke-opacity="0.14" stroke-width="12"/>'),
  'icon.svg must include regular inner border stroke',
)
assert.ok(
  iconSvg.includes('<rect class="small" x="9" y="9" width="494" height="494" rx="103" fill="none" stroke="#16181D" stroke-opacity="0.18" stroke-width="18"/>'),
  'icon.svg must include small inner border stroke',
)

const iconRegularMatch = iconSvg.match(/<g class="regular" transform="translate\(1 -7\) scale\(1\.105\)">([\s\S]*?)<\/g>/)
const iconSmallMatch = iconSvg.match(/<g class="small" transform="translate\(1 -7\) scale\(1\.105\)">([\s\S]*?)<\/g>/)
assert.ok(iconRegularMatch, 'icon.svg must have .regular group with translate(1 -7) scale(1.105)')
assert.ok(iconSmallMatch, 'icon.svg must have .small group with translate(1 -7) scale(1.105)')

const iconRegularPaths = extractAllPaths(iconRegularMatch[1])
const iconSmallPaths = extractAllPaths(iconSmallMatch[1])
assert.equal(iconRegularPaths.length, 5, 'icon.svg .regular must have coat and ribbon paths')
assert.equal(iconRegularPaths[0].fill, '#16181D')
assert.equal(iconRegularPaths[0].fillRule, 'evenodd')
assert.deepEqual(iconRegularPaths.slice(1).map(p => p.fill), ribbonColors)
assert.equal(iconSmallPaths.length, 5, 'icon.svg .small must have coat and ribbon paths')
assert.equal(iconSmallPaths[0].fill, '#16181D')
assert.equal(iconSmallPaths[0].fillRule, 'evenodd')
assert.deepEqual(iconSmallPaths.slice(1).map(p => p.fill), ribbonColors)

const regularBleedPath = iconRegularPaths[0].d
const smallBleedPath = iconSmallPaths[0].d

// 3. Verify PNG IHDR dimensions AND real decoded pixels for all 5 rasterized icons.
const expectedPngSpecs = [
  { rel: '../public/icons/favicon-32.png', w: 32, h: 32, transparentCorners: true },
  { rel: '../public/icons/apple-touch-icon.png', w: 180, h: 180, transparentCorners: false },
  { rel: '../public/icons/icon-192.png', w: 192, h: 192, transparentCorners: true },
  { rel: '../public/icons/icon-512.png', w: 512, h: 512, transparentCorners: true },
  { rel: '../public/icons/maskable-512.png', w: 512, h: 512, transparentCorners: false },
]
for (const spec of expectedPngSpecs) {
  const img = decodePng(spec.rel)
  assert.deepEqual(
    { width: img.width, height: img.height },
    { width: spec.w, height: spec.h },
    `${spec.rel}: expected ${spec.w}x${spec.h}, got ${img.width}x${img.height}`,
  )
  const corners = [
    img.pixelAt(0, 0),
    img.pixelAt(img.width - 1, 0),
    img.pixelAt(0, img.height - 1),
    img.pixelAt(img.width - 1, img.height - 1),
  ]
  for (const [idx, px] of corners.entries()) {
    if (spec.transparentCorners) {
      assert.equal(px.a, 0, `${spec.rel}: corner ${idx} must be transparent, got rgba(${px.r},${px.g},${px.b},${px.a})`)
    } else {
      assert.equal(px.a, 255, `${spec.rel}: corner ${idx} must be opaque, got alpha=${px.a}`)
      assert.ok(
        nearRgb(px, 255, 255, 255, 2),
        `${spec.rel}: corner ${idx} must be pure white #FFFFFF, got rgb(${px.r},${px.g},${px.b})`,
      )
    }
  }

  let whitePixels = 0
  let charcoalPixels = 0
  let brandBluePixels = 0
  let charcoalMinX = img.width
  let charcoalMaxX = -1
  let charcoalMinY = img.height
  let bottomRowCharcoal = 0
  for (let y = 0; y < img.height; y++) {
    for (let x = 0; x < img.width; x++) {
      const i = (y * img.width + x) * 4
      const px = { r: img.rgba[i], g: img.rgba[i + 1], b: img.rgba[i + 2], a: img.rgba[i + 3] }
      if (px.a < 250) continue
      if (nearRgb(px, 255, 255, 255, 2)) whitePixels++
      if (nearRgb(px, 22, 24, 29, 4)) {
        charcoalPixels++
        if (x < charcoalMinX) charcoalMinX = x
        if (x > charcoalMaxX) charcoalMaxX = x
        if (y < charcoalMinY) charcoalMinY = y
        if (y === img.height - 1) bottomRowCharcoal++
      }
      if (nearRgb(px, 50, 100, 190, 12)) brandBluePixels++
    }
  }
  assert.ok(whitePixels > 0, `${spec.rel}: expected pure white (#FFFFFF) plate/muzzle pixels`)
  assert.ok(charcoalPixels > 0, `${spec.rel}: expected charcoal (#16181D) coat pixels`)
  assert.ok(brandBluePixels > 0, `${spec.rel}: expected brand blue (#3264BE) collar pixels`)

  if (spec.rel === '../public/icons/maskable-512.png') {
    const charcoalSpanX = charcoalMaxX - charcoalMinX + 1
    const rightMargin = img.width - 1 - charcoalMaxX
    assert.ok(
      bottomRowCharcoal >= 250,
      `${spec.rel}: expected >= 250 charcoal pixels on bottom row y=${img.height - 1} for bottom-bleed chest, got ${bottomRowCharcoal}`,
    )
    assert.ok(
      charcoalSpanX >= 365,
      `${spec.rel}: expected charcoal horizontal span >= 365px (>= 71% width), got ${charcoalSpanX}px (x=${charcoalMinX}..${charcoalMaxX})`,
    )
    assert.ok(
      charcoalMinY >= 52,
      `${spec.rel}: expected top safe margin minY >= 52px (>= 10%), got ${charcoalMinY}px`,
    )
    assert.ok(
      rightMargin >= 52,
      `${spec.rel}: expected right muzzle safe margin >= 52px (>= 10%), got ${rightMargin}px (maxX=${charcoalMaxX})`,
    )
  }
}

// 4. Verify BrandMark virtual tree structure at size=22 / 32 / 48 and Alert inline BrandMark usage.
const rawUiSrc = readText('../src/components/ui.tsx')
const rawPopoverScrollSrc = readText('../src/components/popoverScroll.ts')
assert.ok(!rawUiSrc.includes('src="/icons/icon.svg"'), 'Alert in ui.tsx must not render <img src="/icons/icon.svg">')
assert.ok(rawUiSrc.includes('<BrandMark size={36} className="alert-icon" />'), 'Alert in ui.tsx must render <BrandMark size={36} className="alert-icon" />')

const transformedUi = rawUiSrc
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const React = globalThis.__blReact;\nconst { cloneElement, createContext, isValidElement, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } = React;\n',
  )
  .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
  .replace(
    /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
    'const Check = () => null, ChevronLeft = () => null, ChevronRight = () => null, CircleAlert = () => null, CircleCheck = () => null, CircleHelp = () => null, Copy = () => null, Info = () => null, TriangleAlert = () => null, X = () => null;\n',
  )
  .replace(/^import \{ errorText \} from '\.\.\/api'\r?\n/m, 'const errorText = (e) => String(e);\n')
  .replace(/^import \{ subscribeLang, t \} from '\.\.\/i18n'\r?\n/m, 'const subscribeLang = () => () => {}, t = (k) => k;\n')
  .replace(/^import \{ isPlainPrimaryClick \} from '\.\.\/linkPolicy'\r?\n/m, 'const isPlainPrimaryClick = () => true;\n')
  .replace(/^import \{ refreshChromeColor \} from '\.\.\/prefs'\r?\n/m, 'const refreshChromeColor = () => {};\n')
  .replace(/^import \{ AppLink \} from '\.\/AppLink'\r?\n/m, "const AppLink = (props) => React.createElement('a', props, props.children);\n")
  .replace(/^import \{[^}]+\} from '\.\/popoverScroll'\r?\n/m, () => rawPopoverScrollSrc.replace(/^export /gm, '') + '\n')

let idCounter = 0
globalThis.__blReact = {
  Fragment: Symbol('Fragment'),
  createElement(type, props, ...children) {
    const flat = children.flat(Infinity).filter((c) => c !== null && c !== undefined && c !== false && c !== true)
    return { type, props: { ...(props ?? {}), children: flat } }
  },
  cloneElement: (el, p) => ({ ...el, props: { ...el.props, ...p } }),
  isValidElement: (v) => Boolean(v && typeof v === 'object' && 'type' in v),
  createContext: (v) => ({ _v: v, Provider: () => null }),
  useContext: (c) => c._v,
  useState: (init) => [typeof init === 'function' ? init() : init, () => {}],
  useRef: (init) => ({ current: init }),
  useCallback: (fn) => fn,
  useEffect: () => {},
  useLayoutEffect: () => {},
  useId: () => `bl-id-${++idCounter}`,
}

const { outputText: uiJs } = ts.transpileModule(transformedUi, {
  compilerOptions: {
    module: ts.ModuleKind.ESNext,
    target: ts.ScriptTarget.ES2022,
    jsx: ts.JsxEmit.React,
  },
})
const uiMod = await import(`data:text/javascript;base64,${Buffer.from(uiJs).toString('base64')}`)

const seenClipIds = new Set()
function assertBrandMarkTree(node, expectedSize, expectedClass, isSmall) {
  assert.equal(node.type, 'svg')
  assert.equal(node.props.viewBox, '0 0 512 512')
  assert.equal(node.props.width, expectedSize)
  assert.equal(node.props.height, expectedSize)
  assert.deepEqual(node.props.style, { width: expectedSize, height: expectedSize })
  assert.equal(node.props.className, expectedClass)
  assert.equal(node.props['aria-hidden'], 'true')

  const children = node.props.children
  const defs = children.find((c) => c.type === 'defs')
  const clippedGroup = children.find((c) => c.type === 'g')
  const borderRect = children.find((c) => c.type === 'rect')
  assert.ok(defs, 'BrandMark must render <defs>')
  assert.ok(clippedGroup, 'BrandMark must render clipped <g>')
  assert.ok(borderRect, 'BrandMark must render outer inner-stroke <rect>')

  const clipPath = defs.props.children.find((c) => c.type === 'clipPath')
  assert.ok(clipPath && clipPath.props.id, 'BrandMark must define <clipPath id={useId()}>')
  assert.ok(!seenClipIds.has(clipPath.props.id), 'BrandMark clipPath id must be unique per instance via useId()')
  seenClipIds.add(clipPath.props.id)
  assert.equal(clippedGroup.props.clipPath, `url(#${clipPath.props.id})`)

  const plateRect = clippedGroup.props.children.find((c) => c.type === 'rect')
  const dogGroup = clippedGroup.props.children.find((c) => c.type === 'g')
  assert.ok(plateRect, 'BrandMark must render pure white plate <rect>')
  assert.equal(plateRect.props.fill, '#FFFFFF')
  assert.equal(plateRect.props.rx, '112')
  assert.ok(dogGroup, 'BrandMark must render transformed dog <g>')
  assert.equal(dogGroup.props.transform, 'translate(1 -7) scale(1.105)')

  const paths = dogGroup.props.children.filter((c) => c.type === 'path')
  assert.equal(paths.length, 5, 'BrandMark dog group must contain coat and ribbon paths')
  assert.equal(paths[0].props.fill, '#16181D')
  assert.equal(paths[0].props.fillRule, 'evenodd')
  assert.equal(normPath(paths[0].props.d), isSmall ? smallBleedPath : regularBleedPath)
  const expected = isSmall ? iconSmallPaths : iconRegularPaths
  for (let i = 1; i < expected.length; i++) {
    assert.equal(paths[i].props.fill, expected[i].fill)
    assert.equal(normPath(paths[i].props.d), expected[i].d)
  }

  assert.equal(borderRect.props.fill, 'none')
  assert.equal(borderRect.props.stroke, '#16181D')
  if (isSmall) {
    assert.equal(borderRect.props.x, '9')
    assert.equal(borderRect.props.y, '9')
    assert.equal(borderRect.props.width, '494')
    assert.equal(borderRect.props.height, '494')
    assert.equal(borderRect.props.rx, '103')
    assert.equal(borderRect.props.strokeOpacity, '0.18')
    assert.equal(borderRect.props.strokeWidth, 18)
  } else {
    assert.equal(borderRect.props.x, '6')
    assert.equal(borderRect.props.y, '6')
    assert.equal(borderRect.props.width, '500')
    assert.equal(borderRect.props.height, '500')
    assert.equal(borderRect.props.rx, '106')
    assert.equal(borderRect.props.strokeOpacity, '0.14')
    assert.equal(borderRect.props.strokeWidth, 12)
  }
}

assertBrandMarkTree(uiMod.BrandMark({}), 22, 'brand-mark', true)
assertBrandMarkTree(uiMod.BrandMark({ size: 22 }), 22, 'brand-mark', true)
assertBrandMarkTree(uiMod.BrandMark({ size: 32 }), 32, 'brand-mark', true)
assertBrandMarkTree(uiMod.BrandMark({ size: 48 }), 48, 'brand-mark', false)
assertBrandMarkTree(uiMod.BrandMark({ size: 36, className: 'alert-icon' }), 36, 'alert-icon', false)
assertBrandMarkTree(uiMod.BrandMark({ size: 48, className: 'alert-icon' }), 48, 'alert-icon', false)

// 5. Verify index.html, manifest.webmanifest, sw.js, README.md, and README.zh-CN.md references.
const indexHtml = readText('../index.html')
assert.ok(
  indexHtml.includes('<link rel="manifest" href="/manifest.webmanifest" />'),
  'index.html must keep /manifest.webmanifest without query parameters',
)
assert.ok(
  indexHtml.includes('<link rel="icon" href="/icons/icon.svg?v=4" type="image/svg+xml" />'),
  'index.html must reference /icons/icon.svg?v=4',
)
assert.ok(
  indexHtml.includes('<link rel="icon" href="/icons/favicon-32.png?v=4" sizes="32x32" type="image/png" />'),
  'index.html must reference /icons/favicon-32.png?v=4 fallback',
)
assert.ok(
  indexHtml.includes('<link rel="apple-touch-icon" href="/icons/apple-touch-icon.png?v=4" />'),
  'index.html must reference /icons/apple-touch-icon.png?v=4',
)
assert.ok(!indexHtml.includes('?v=3'), 'index.html must not retain stale ?v=3 icon query parameters')
assert.doesNotMatch(
  indexHtml,
  /['"]\/icons\/icon-192\.png['"]/,
  'index.html must not retain unversioned /icons/icon-192.png references',
)

const manifestRaw = readText('../public/manifest.webmanifest')
assert.ok(!manifestRaw.includes('?v=3'), 'manifest.webmanifest must not retain stale ?v=3 icon query parameters')
assert.doesNotMatch(
  manifestRaw,
  /['"]\/icons\/icon-192\.png['"]/,
  'manifest.webmanifest must not retain unversioned /icons/icon-192.png references',
)
const manifest = JSON.parse(manifestRaw)
assert.equal(manifest.background_color, '#ffffff', 'manifest background_color must match pure white icon plate #ffffff')
assert.equal(manifest.theme_color, '#f6f7f9', 'manifest theme_color must remain #f6f7f9')
const manifestIconSrcs = new Set((manifest.icons ?? []).map((i) => i.src))
assert.ok(manifestIconSrcs.has('/icons/icon-192.png?v=4'))
assert.ok(manifestIconSrcs.has('/icons/icon-512.png?v=4'))
assert.ok(manifestIconSrcs.has('/icons/maskable-512.png?v=4'))

const swJs = readText('../public/sw.js')
assert.ok(!swJs.includes('?v=3'), 'sw.js must not retain stale ?v=3 icon query parameters')
assert.equal(
  (swJs.match(/icon:\s*'\/icons\/icon-192\.png\?v=4'/g) ?? []).length,
  3,
  'sw.js must use /icons/icon-192.png?v=4 for all 3 notification icons',
)
assert.equal(
  (swJs.match(/badge:\s*'\/icons\/icon-192\.png\?v=4'/g) ?? []).length,
  3,
  'sw.js must use /icons/icon-192.png?v=4 for all 3 notification badges',
)
assert.doesNotMatch(
  swJs,
  /['"]\/icons\/icon-192\.png['"]/,
  'sw.js must not retain unversioned /icons/icon-192.png references',
)

const readmeEn = readText('../../README.md')
const readmeZh = readText('../../README.zh-CN.md')
for (const [name, md] of [
  ['README.md', readmeEn],
  ['README.zh-CN.md', readmeZh],
]) {
  assert.ok(md.includes('<picture>'), `${name}: must use <picture> for theme-aware lockup`)
  assert.ok(
    md.includes('<source media="(prefers-color-scheme: dark)" srcset="docs/brand/corral-lockup-dark.svg">'),
    `${name}: must reference docs/brand/corral-lockup-dark.svg for dark mode`,
  )
  assert.ok(
    md.includes('<img src="docs/brand/corral-lockup.svg" height="80" alt="Corral">'),
    `${name}: must reference docs/brand/corral-lockup.svg`,
  )
  assert.ok(!md.includes('<h1 align="center">Corral</h1>'), `${name}: must not retain duplicate <h1 align="center">Corral</h1>`)
}

console.log('test-brand-logo: ok')
