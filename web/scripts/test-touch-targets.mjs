import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

// Locate the coarse-pointer attachment block using balanced braces and parse exact pixel values.
function findMediaBlock(text, needle) {
  const idx = text.indexOf(needle)
  assert.ok(idx >= 0, `expected ${needle} in terminal.css`)
  const start = text.lastIndexOf('@media (pointer: coarse)', idx)
  assert.ok(start >= 0, `expected @media (pointer: coarse) enclosing ${needle}`)
  const open = text.indexOf('{', start)
  let depth = 0
  for (let i = open; i < text.length; i++) {
    if (text[i] === '{') depth++
    else if (text[i] === '}') {
      depth--
      if (depth === 0) return text.slice(start, i + 1)
    }
  }
  assert.fail('unclosed @media block')
}
const block = findMediaBlock(css, '.attach-chip.is-pic .attach-x::after')

// Ensure the thumbnail tile allows the corner button hit area to extend outward
// while the preview button itself still clips the rounded image.
assert.match(block, /\.attach-chip\.is-pic\s*\{\s*overflow:\s*visible;\s*\}/)
assert.match(block, /\.attach-chip\.is-pic\s+\.attach-open\s*\{[^}]*overflow:\s*hidden;/)

const stripPadTop = Number(/\.attach-strip\s*\{[^}]*padding-top:\s*(\d+)px/.exec(block)?.[1])
const stripGap = Number(/\.attach-strip\s*\{[^}]*gap:\s*(\d+)px/.exec(block)?.[1])
const btnMatch = /\.attach-chip\.is-pic\s+\.attach-x\s*\{\s*top:\s*(-?\d+)px;\s*right:\s*(-?\d+)px;\s*width:\s*(\d+)px;\s*height:\s*(\d+)px;\s*\}/.exec(block)
assert.ok(btnMatch, 'expected explicit top/right/width/height on .attach-chip.is-pic .attach-x')
const [, btnTopStr, btnRightStr, btnWStr, btnHStr] = btnMatch
const btnTop = Number(btnTopStr)
const btnRight = Number(btnRightStr)
const btnW = Number(btnWStr)
const btnH = Number(btnHStr)

const insetMatch = /\.attach-chip\.is-pic\s+\.attach-x::after\s*\{[^}]*inset:\s*(-?\d+)px(?:\s+(-?\d+)px)?(?:\s+(-?\d+)px)?(?:\s+(-?\d+)px)?;/.exec(block)
assert.ok(insetMatch, 'expected inset on .attach-chip.is-pic .attach-x::after')
const iTop = Number(insetMatch[1])
const iRight = Number(insetMatch[2] ?? insetMatch[1])
const iBottom = Number(insetMatch[3] ?? insetMatch[1])
const iLeft = Number(insetMatch[4] ?? insetMatch[2] ?? insetMatch[1])

// Tile box is 56x56 ([0..56, 0..56]); center is (28, 28).
const TILE = 56
const btnLeft = TILE - btnRight - btnW
const btnBottom = btnTop + btnH

const hitLeft = btnLeft + iLeft
const hitRight = btnLeft + btnW - iRight
const hitTop = btnTop + iTop
const hitBottom = btnBottom - iBottom

const hitW = hitRight - hitLeft
const hitH = hitBottom - hitTop

// 1. Delete hit box is >= 32x32 for comfortable tapping.
assert.ok(hitW >= 32, `expected delete hit width >= 32px, got ${hitW}`)
assert.ok(hitH >= 32, `expected delete hit height >= 32px, got ${hitH}`)

// 2. Delete hit box does NOT cover the thumbnail center (28, 28) — tapping center previews.
const center = TILE / 2
const coversCenter = hitLeft <= center && center <= hitRight && hitTop <= center && center <= hitBottom
assert.equal(coversCenter, false, `delete hit box [${hitLeft}..${hitRight}, ${hitTop}..${hitBottom}] must not cover thumbnail center (${center}, ${center})`)
assert.ok(hitLeft > center, `expected hitLeft (${hitLeft}) strictly right of center (${center})`)
assert.ok(hitBottom < center, `expected hitBottom (${hitBottom}) strictly above center (${center})`)

// 3. Outward expansion fits inside .attach-strip top padding and does not overlap adjacent chip.
assert.ok(-hitTop <= stripPadTop, `expected top extension (${-hitTop}px) <= .attach-strip padding-top (${stripPadTop}px)`)
assert.ok(hitRight <= TILE + stripGap, `expected hitRight (${hitRight}px) <= next chip start (${TILE + stripGap}px)`)

console.log('touch-targets: all tests passed')
