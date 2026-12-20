// Regression guard: verifies that default Markdown rendering (allowHtml=false,
// used in conversations and history previews) produces byte-for-byte identical
// HTML to base commit 8e592afb across all repository Markdown files and
// conversation-style edge cases.

import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { dirname, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const repoRoot = resolve(webDir, '..')

globalThis.__TEST_REACT__ = React

function transpileToDataUrl(src, replacements = {}, isJsx = false) {
  let code = src
  for (const [from, to] of Object.entries(replacements)) {
    code = code.replaceAll(`'${from}'`, `'${to}'`).replaceAll(`"${from}"`, `"${to}"`)
  }
  const js = ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isJsx ? { jsx: ts.JsxEmit.React, jsxFactory: 'React.createElement', jsxFragmentFactory: 'React.Fragment' } : {}),
    },
  }).outputText
  const withReact = isJsx ? `import React from '${replacements.react}';\n${js}` : js
  return `data:text/javascript;base64,${Buffer.from(withReact).toString('base64')}`
}

function loadFile(absPath, replacements = {}, isJsx = false) {
  return transpileToDataUrl(readFileSync(absPath, 'utf8'), replacements, isJsx)
}

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const Component = React.Component
export const createContext = React.createContext
export const Fragment = React.Fragment
export const useContext = React.useContext
export const useEffect = React.useEffect
export const useLayoutEffect = React.useLayoutEffect
export const useRef = React.useRef
export const useState = React.useState
export default React
`,
).toString('base64')}`

const lucideStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export function Check() { return React.createElement('svg') }
export function ChevronLeft() { return React.createElement('svg') }
export function ChevronRight() { return React.createElement('svg') }
`,
).toString('base64')}`

const codeStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export function Code({ text }) { return React.createElement('code', null, text) }
`,
).toString('base64')}`

const i18nStubUrl = `data:text/javascript;base64,${Buffer.from('export function t(k) { return k }\n').toString('base64')}`
const routerStubUrl = `data:text/javascript;base64,${Buffer.from('export function navigate() {}\n').toString('base64')}`

const linkPolicyUrl = loadFile(join(webDir, 'src/linkPolicy.ts'))
const appLinkUrl = loadFile(
  join(webDir, 'src/components/AppLink.tsx'),
  {
    react: reactStubUrl,
    '../linkPolicy': linkPolicyUrl,
    '../router': routerStubUrl,
  },
  true,
)
const htmlSanitizeUrl = loadFile(join(webDir, 'src/terminal/htmlSanitize.ts'))

const commonMap = {
  react: reactStubUrl,
  './Code': codeStubUrl,
  '../i18n': i18nStubUrl,
  'lucide-react': lucideStubUrl,
  '../components/AppLink': appLinkUrl,
  '../linkPolicy': linkPolicyUrl,
  './htmlSanitize': htmlSanitizeUrl,
}

const currentMdUrl = loadFile(join(webDir, 'src/terminal/markdown.tsx'), commonMap, true)
const { Markdown: CurrentMarkdown } = await import(currentMdUrl)

// Always assert the two specific Item I conversation regressions even in
// shallow CI clones where git commit 8e592afb may not be fetched.
{
  const relUrl = renderToStaticMarkup(
    React.createElement(CurrentMarkdown, { text: 'See [Visit https://example.org](docs/guide.md) for details.' }),
  )
  assert.equal(
    relUrl,
    '<p>See Visit <a href="https://example.org/" target="_blank" rel="noopener noreferrer">https://example.org</a> for details.</p>',
    `relative link wrapping https URL regressed: ${relUrl}`,
  )
  const relImg = renderToStaticMarkup(React.createElement(CurrentMarkdown, { text: 'Badge: [![Logo](logo.png)](docs/)' }))
  assert.equal(relImg, '<p>Badge: !Logo</p>', `relative link wrapping markdown image regressed: ${relImg}`)
}

let baseMdSrc = null
try {
  baseMdSrc = execFileSync('git', ['show', '8e592afb:web/src/terminal/markdown.tsx'], {
    cwd: repoRoot,
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  })
} catch (err) {
  if (process.env.REQUIRE_GIT_BASE) throw err
  console.log('markdown-default-parity: static regressions passed (skipped git 8e592afb comparison: commit unavailable in this checkout)')
  process.exit(0)
}
const baseMdUrl = transpileToDataUrl(baseMdSrc, commonMap, true)
const { Markdown: BaseMarkdown } = await import(baseMdUrl)

function collectRepoMarkdown(dir, out = []) {
  for (const name of readdirSync(dir).sort()) {
    const full = join(dir, name)
    const st = statSync(full)
    if (st.isDirectory()) collectRepoMarkdown(full, out)
    else if (name.endsWith('.md')) out.push(full)
  }
  return out
}

const repoMdFiles = [
  ...readdirSync(repoRoot)
    .filter((n) => n.endsWith('.md'))
    .sort()
    .map((n) => join(repoRoot, n)),
  ...collectRepoMarkdown(join(repoRoot, 'docs')),
]

assert.ok(repoMdFiles.length >= 10, `expected repo markdown files, found ${repoMdFiles.length}`)

const conversationSamples = [
  {
    name: 'relative link wrapping https URL without FileLinkOf handler',
    text: 'See [Visit https://example.org](docs/guide.md) for details.',
  },
  {
    name: 'relative link wrapping markdown image syntax without FileLinkOf handler',
    text: 'Badge: [![Logo](logo.png)](docs/)',
  },
  {
    name: 'mixed conversation formatting, code, file links, HTML literals',
    text: [
      'Check `src/main.go:12` and [a.ts](src/a.ts#L42) and [abs](/home/dev/a.go).',
      'Compare `x < y`, raw x<y, **bold <kbd>Esc</kbd>**, and `<script>alert(1)</script>`.',
      '<p align="center"><img src="docs/logo.png"></p>',
      'Line one  \nLine two\\\nLine three',
    ].join('\n\n'),
  },
  {
    name: 'inline br and emphasis edge cases',
    text: '| A | B |\n|---|---|\n| foo<br>bar | **a<b and c>d** |\n\nCall `<Widget />` here.  \nNext line.',
  },
]

let checked = 0
for (const soft of [false, true]) {
  for (const file of repoMdFiles) {
    const rel = relative(repoRoot, file)
    const text = readFileSync(file, 'utf8')
    const want = renderToStaticMarkup(React.createElement(BaseMarkdown, { text, soft }))
    const got = renderToStaticMarkup(React.createElement(CurrentMarkdown, { text, soft }))
    assert.equal(got, want, `default-mode (allowHtml=false, soft=${soft}) drift on ${rel}`)
    checked++
  }
  for (const sample of conversationSamples) {
    const want = renderToStaticMarkup(React.createElement(BaseMarkdown, { text: sample.text, soft }))
    const got = renderToStaticMarkup(React.createElement(CurrentMarkdown, { text: sample.text, soft }))
    assert.equal(got, want, `default-mode (allowHtml=false, soft=${soft}) drift on sample "${sample.name}"\nwant: ${want}\ngot:  ${got}`)
    checked++
  }
}

console.log(`markdown-default-parity: passed (${checked} renders across ${repoMdFiles.length} repo docs + ${conversationSamples.length} conversation samples)`)
