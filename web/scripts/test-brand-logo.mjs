import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const relPath = (rel) => fileURLToPath(new URL(rel, import.meta.url))
const readText = (rel) => readFileSync(relPath(rel), 'utf8')
const readBuf = (rel) => readFileSync(relPath(rel))

const normPath = (d) => d.replace(/\s+/g, ' ').trim()

function extractPathD(svg, contextLabel) {
  const m = svg.match(/<path[^>]*\bd="([^"]+)"/)
  assert.ok(m, `${contextLabel}: expected <path d="...">`)
  return normPath(m[1])
}

function readPngDimensions(rel) {
  const buf = readBuf(rel)
  const sig = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])
  assert.ok(buf.length >= 24, `${rel}: PNG buffer too short`)
  assert.ok(buf.subarray(0, 8).equals(sig), `${rel}: invalid PNG signature`)
  assert.equal(buf.subarray(12, 16).toString('ascii'), 'IHDR', `${rel}: missing IHDR chunk`)
  return {
    width: buf.readUInt32BE(16),
    height: buf.readUInt32BE(20),
  }
}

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

// 2. Verify docs/brand/*.svg and web/public/icons/icon.svg structure & optical refinements.
const corralSvg = readText('../../docs/brand/corral.svg')
const corralSmallSvg = readText('../../docs/brand/corral-small.svg')
const lockupLightSvg = readText('../../docs/brand/corral-lockup.svg')
const lockupDarkSvg = readText('../../docs/brand/corral-lockup-dark.svg')
const iconSvg = readText('../public/icons/icon.svg')

const regularPath = extractPathD(corralSvg, 'docs/brand/corral.svg')
const smallPath = extractPathD(corralSmallSvg, 'docs/brand/corral-small.svg')

assert.ok(!corralSvg.includes('<rect'), 'docs/brand/corral.svg should be standalone mark without plate rect')
assert.ok(!corralSmallSvg.includes('<rect'), 'docs/brand/corral-small.svg should be standalone mark without plate rect')
assert.ok(smallPath.startsWith('M 76 453 C 82 356 112 262 160 195'), 'small path must use smoothed back-neck curve')
assert.ok(!smallPath.includes('L 101 328'), 'small path must not retain old jagged fur-spike notch')
assert.ok(smallPath.includes('L 252 146') && smallPath.includes('M 272 120'), 'small path must keep widened ear separation')

// icon.svg: unified high-contrast #E8EFF8 plate + inner stroke, no .night white-stroke branch, two optical sizes.
assert.ok(!iconSvg.includes('.night'), 'icon.svg must not contain .night dark sticker branch')
assert.ok(!iconSvg.includes('prefers-color-scheme: dark'), 'icon.svg must not contain prefers-color-scheme: dark branch')
assert.ok(!iconSvg.includes('stroke="#F4F8FF"'), 'icon.svg must not use white sticker stroke')
assert.ok(iconSvg.includes('@media (max-width: 32px)'), 'icon.svg must switch optical paths at max-width: 32px')
assert.ok(iconSvg.includes('<rect width="512" height="512" rx="112" fill="#E8EFF8"/>'), 'icon.svg must use unified #E8EFF8 rounded plate')
assert.ok(
  iconSvg.includes('<rect x="4" y="4" width="504" height="504" rx="108" fill="none" stroke="#142540" stroke-opacity="0.08" stroke-width="8"/>'),
  'icon.svg must include subtle inner border stroke',
)

const iconRegularMatch = iconSvg.match(/<g class="regular">([\s\S]*?)<\/g>/)
const iconSmallMatch = iconSvg.match(/<g class="small">([\s\S]*?)<\/g>/)
assert.ok(iconRegularMatch, 'icon.svg must have .regular group')
assert.ok(iconSmallMatch, 'icon.svg must have .small group')
assert.equal(extractPathD(iconRegularMatch[1], 'icon.svg .regular'), regularPath, 'icon.svg .regular path must match docs/brand/corral.svg')
assert.equal(extractPathD(iconSmallMatch[1], 'icon.svg .small'), smallPath, 'icon.svg .small path must match docs/brand/corral-small.svg')

// Lockups: light & dark optical alignment and zero white sticker stroke.
assert.ok(!lockupDarkSvg.includes('stroke="#F4F8FF"'), 'corral-lockup-dark.svg must not apply white stroke to naked dog')
assert.ok(lockupDarkSvg.includes('rx="112" fill="#E8EFF8"'), 'corral-lockup-dark.svg must place dog on #E8EFF8 rounded badge')
assert.ok(lockupDarkSvg.includes('fill="#F4F8FF"'), 'corral-lockup-dark.svg must render #F4F8FF wordmark')
for (const [name, svg] of [
  ['corral-lockup.svg', lockupLightSvg],
  ['corral-lockup-dark.svg', lockupDarkSvg],
]) {
  assert.ok(svg.includes('M 355 4 H 373 V 102 H 355 Z'), `${name}: letter l must align top to y=4 with tightened kerning`)
  assert.ok(!svg.includes('M 360 2 H 378'), `${name}: old unaligned letter l path must be replaced`)
  assert.ok(svg.includes('M 323 40 V 32 H 341 V 102'), `${name}: letter a must use tightened kerning`)
}

// 3. Verify PNG IHDR dimensions for all 5 rasterized icons.
const expectedPngSizes = [
  ['../public/icons/favicon-32.png', 32, 32],
  ['../public/icons/apple-touch-icon.png', 180, 180],
  ['../public/icons/icon-192.png', 192, 192],
  ['../public/icons/icon-512.png', 512, 512],
  ['../public/icons/maskable-512.png', 512, 512],
]
for (const [rel, w, h] of expectedPngSizes) {
  const dim = readPngDimensions(rel)
  assert.deepEqual(dim, { width: w, height: h }, `${rel}: expected ${w}x${h}, got ${dim.width}x${dim.height}`)
}

// 4. Verify BrandMark optical-size switching (22px, 32px -> .small; 48px -> .regular) and Alert inline BrandMark usage.
const rawUiSrc = readText('../src/components/ui.tsx')
const rawPopoverScrollSrc = readText('../src/components/popoverScroll.ts')
assert.ok(!rawUiSrc.includes('src="/icons/icon.svg"'), 'Alert in ui.tsx must not render <img src="/icons/icon.svg">')
assert.ok(rawUiSrc.includes('<BrandMark size={48} className="alert-icon" />'), 'Alert in ui.tsx must render <BrandMark size={48} className="alert-icon" />')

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
  useId: () => 'bl-id',
}

const { outputText: uiJs } = ts.transpileModule(transformedUi, {
  compilerOptions: {
    module: ts.ModuleKind.ESNext,
    target: ts.ScriptTarget.ES2022,
    jsx: ts.JsxEmit.React,
  },
})
const uiMod = await import(`data:text/javascript;base64,${Buffer.from(uiJs).toString('base64')}`)

function assertBrandMarkTree(node, expectedSize, expectedClass, expectedPath) {
  assert.equal(node.type, 'svg')
  assert.equal(node.props.viewBox, '0 0 512 512')
  assert.equal(node.props.width, expectedSize)
  assert.equal(node.props.height, expectedSize)
  assert.equal(node.props.className, expectedClass)
  assert.equal(node.props['aria-hidden'], 'true')
  const children = node.props.children
  const rects = children.filter((c) => c.type === 'rect')
  const paths = children.filter((c) => c.type === 'path')
  assert.equal(rects.length, 2, 'BrandMark must render plate rect and inner stroke rect')
  assert.equal(rects[0].props.fill, '#E8EFF8')
  assert.equal(rects[1].props.stroke, '#142540')
  assert.equal(rects[1].props.strokeOpacity, '0.08')
  assert.equal(paths.length, 1)
  assert.equal(paths[0].props.fill, '#142540')
  assert.equal(paths[0].props.fillRule, 'evenodd')
  assert.equal(normPath(paths[0].props.d), expectedPath)
}

assertBrandMarkTree(uiMod.BrandMark({}), 22, 'brand-mark', smallPath)
assertBrandMarkTree(uiMod.BrandMark({ size: 22 }), 22, 'brand-mark', smallPath)
assertBrandMarkTree(uiMod.BrandMark({ size: 32 }), 32, 'brand-mark', smallPath)
assertBrandMarkTree(uiMod.BrandMark({ size: 48, className: 'alert-icon' }), 48, 'alert-icon', regularPath)

// 5. Verify index.html, manifest.webmanifest, README.md, and README.zh-CN.md references.
const indexHtml = readText('../index.html')
assert.ok(indexHtml.includes('<link rel="icon" href="/icons/icon.svg" type="image/svg+xml" />'), 'index.html must reference /icons/icon.svg')
assert.ok(
  indexHtml.includes('<link rel="icon" href="/icons/favicon-32.png" sizes="32x32" type="image/png" />'),
  'index.html must reference /icons/favicon-32.png fallback',
)
assert.ok(
  indexHtml.includes('<link rel="apple-touch-icon" href="/icons/apple-touch-icon.png" />'),
  'index.html must keep /icons/apple-touch-icon.png',
)

const manifest = JSON.parse(readText('../public/manifest.webmanifest'))
assert.equal(manifest.background_color, '#e8eff8', 'manifest background_color must match icon plate #e8eff8')
assert.equal(manifest.theme_color, '#f6f7f9', 'manifest theme_color must remain #f6f7f9')
const manifestIconSrcs = new Set((manifest.icons ?? []).map((i) => i.src))
assert.ok(manifestIconSrcs.has('/icons/icon-192.png'))
assert.ok(manifestIconSrcs.has('/icons/icon-512.png'))
assert.ok(manifestIconSrcs.has('/icons/maskable-512.png'))

const readmeEn = readText('../../README.md')
const readmeZh = readText('../../README.zh-CN.md')
assert.ok(
  readmeEn.includes('<img src="web/public/icons/icon.svg" width="72" height="72" alt="Corral logo: a border collie with a terminal prompt collar">'),
  'README.md must reference updated border collie icon alt',
)
assert.ok(
  readmeZh.includes('<img src="web/public/icons/icon.svg" width="72" height="72" alt="Corral 徽标：佩戴终端提示符项圈的边境牧羊犬">'),
  'README.zh-CN.md must reference updated border collie icon alt',
)

console.log('test-brand-logo: ok')
