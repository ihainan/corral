import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/linkPolicy.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  isAppRoutePath,
  classifyLink,
  isExternalLink,
  shouldOpenInNewTab,
  linkTargetProps,
  isPlainPrimaryClick,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

const BASE = 'https://corral.example.com/agents?s=abc'

// 1. Cross-origin http(s) URLs are external and default to opening in a new tab with noopener noreferrer.
for (const url of [
  'https://github.com/org/repo/pull/42',
  'http://example.com/docs',
  'https://sub.corral.example.com/',
  'https://corral.example.com:8443/agents',
  'http://corral.example.com/agents', // different scheme -> different origin
  '//other.example.com/path?q=1', // protocol-relative external
  '///other.example.com/path',
]) {
  const info = classifyLink(url, BASE)
  assert.equal(info.kind, 'external-http', `expected external-http for ${url}`)
  assert.equal(info.external, true, `expected external for ${url}`)
  assert.equal(info.openInNewTab, true, `expected openInNewTab for ${url}`)
  assert.equal(info.safe, true, `expected safe for ${url}`)
  assert.equal(isExternalLink(url, BASE), true)
  assert.equal(shouldOpenInNewTab(url, BASE), true)
  assert.deepEqual(linkTargetProps(url, BASE), { target: '_blank', rel: 'noopener noreferrer' })
}

// 2. Same-origin absolute URLs pointing to Corral SPA routes stay in the current window.
for (const [url, wantPath] of [
  ['https://corral.example.com/', '/'],
  ['https://corral.example.com/agents?s=abc&pane=w1:p1', '/agents?s=abc&pane=w1:p1'],
  ['https://CORRAL.EXAMPLE.COM:443/hosts/3/edit', '/hosts/3/edit'],
  ['https://corral.example.com/t/deadbeef#top', '/t/deadbeef#top'],
  ['//corral.example.com/keys', '/keys'],
]) {
  const info = classifyLink(url, BASE)
  assert.equal(info.kind, 'internal-app', `expected internal-app for ${url}`)
  assert.equal(info.external, false, `expected internal for ${url}`)
  assert.equal(info.openInNewTab, false, `expected same-window for ${url}`)
  assert.equal(info.spaPath, wantPath, `expected spaPath for ${url}`)
  assert.equal(isExternalLink(url, BASE), false)
  assert.equal(shouldOpenInNewTab(url, BASE), false)
  assert.deepEqual(linkTargetProps(url, BASE), {})
}

// 3. Relative paths stay in the current window and resolve against the current page URL.
for (const [url, wantPath] of [
  ['/', '/'],
  ['/hosts', '/hosts'],
  ['/hosts/new', '/hosts/new'],
  ['/hosts/12/edit', '/hosts/12/edit'],
  ['/hosts/12/diagnostics', '/hosts/12/diagnostics'],
  ['/agents', '/agents'],
  ['/inbox', '/inbox'],
  ['/inbox?tab=recent', '/inbox?tab=recent'],
  ['/subscriptions', '/subscriptions'],
  ['/subscriptions?via=chat', '/subscriptions?via=chat'],
  ['/t', '/t'],
  ['/t/sess1', '/t/sess1'],
  ['/w/sess1', '/w/sess1'],
  ['/keys', '/keys'],
  ['/settings', '/settings'],
  ['/settings/chat', '/settings/chat'],
  ['/settings/chat/voice', '/settings/chat/voice'],
  ['/recordings', '/recordings'],
  ['/recordings/99', '/recordings/99'],
  ['/admin/users', '/admin/users'],
  ['/admin/users/2', '/admin/users/2'],
  ['/admin/audit', '/admin/audit'],
  ['/admin/settings', '/admin/settings'],
  ['/invite/tok123', '/invite/tok123'],
  ['./keys', '/keys'],
  ['../settings', '/settings'],
  ['?s=next', '/agents?s=next'],
]) {
  const info = classifyLink(url, BASE)
  assert.equal(info.kind, 'internal-app', `expected internal-app for ${url}`)
  assert.equal(info.external, false)
  assert.equal(info.openInNewTab, false)
  assert.equal(info.spaPath, wantPath)
  assert.deepEqual(linkTargetProps(url, BASE), {})
}

// 4. Hash-only and empty hrefs stay in the current document.
for (const url of ['', '   ', '#section-1']) {
  const info = classifyLink(url, BASE)
  assert.equal(info.kind, 'hash')
  assert.equal(info.external, false)
  assert.equal(info.openInNewTab, false)
  assert.equal(info.safe, true)
  assert.deepEqual(linkTargetProps(url, BASE), {})
}

// 5. Same-origin non-SPA endpoints (static notices, API downloads, OIDC start) are not external,
//    stay native by default, and get target="_blank" + rel="noopener noreferrer" when forceNewTab=true.
for (const url of [
  '/THIRD-PARTY-NOTICES.txt',
  '/api/recordings/42/cast?download=1',
  '/api/auth/oidc/start?next=%2F',
  'https://corral.example.com/THIRD-PARTY-NOTICES.txt',
]) {
  const info = classifyLink(url, BASE)
  assert.equal(info.kind, 'same-origin-other', `expected same-origin-other for ${url}`)
  assert.equal(info.external, false)
  assert.equal(info.openInNewTab, false)
  assert.equal(info.spaPath, undefined)
  assert.deepEqual(linkTargetProps(url, BASE), {})
  assert.deepEqual(linkTargetProps(url, BASE, true), { target: '_blank', rel: 'noopener noreferrer' })
}

// 6. External OS protocols (mailto:, tel:, sms:) count as external (never intercepted by SPA router),
//    but do NOT set target="_blank" (which would spawn an empty blank tab alongside the OS app).
for (const url of ['mailto:support@example.com', 'MAILTO:ops@example.com?subject=hi', 'tel:+8613800138000', 'sms:+15551234']) {
  const info = classifyLink(url, BASE)
  assert.equal(info.kind, 'external-scheme', `expected external-scheme for ${url}`)
  assert.equal(info.external, true)
  assert.equal(info.openInNewTab, false)
  assert.equal(info.safe, true)
  assert.equal(isExternalLink(url, BASE), true)
  assert.equal(shouldOpenInNewTab(url, BASE), false)
  assert.equal(shouldOpenInNewTab(url, BASE, true), false)
  assert.deepEqual(linkTargetProps(url, BASE), {})
  assert.deepEqual(linkTargetProps(url, BASE, true), {})
}

// 7. Unsafe schemes and control-character smuggling are rejected.
for (const url of [
  'javascript:alert(1)',
  'JAVASCRIPT:void(0)',
  'data:text/html,<script>alert(1)</script>',
  'vbscript:msgbox(1)',
  'file:///etc/passwd',
  'https://example.com/\nfoo',
  'https://example.com/\x07bell',
  'https://example.com/\x00null',
  'https://example.com/\x7fdel',
  '\thttps://example.com/leading-tab',
  'https://example.com/trailing-cr\r',
  '#sec\x07tion',
  'http://[invalid',
]) {
  const info = classifyLink(url, BASE)
  assert.equal(info.kind, 'unsafe', `expected unsafe for ${JSON.stringify(url)}`)
  assert.equal(info.safe, false)
  assert.equal(info.normalizedHref, undefined)
  assert.equal(info.openInNewTab, false)
  assert.equal(shouldOpenInNewTab(url, BASE, true), false)
  assert.deepEqual(linkTargetProps(url, BASE, true), {})
}

// 7b. Accepted links return canonical normalizedHref.
assert.equal(
  classifyLink('  https://EXAMPLE.COM:443/docs/../guide?a=1  ', BASE).normalizedHref,
  'https://example.com/guide?a=1',
)
assert.equal(
  classifyLink('https://CORRAL.EXAMPLE.COM:443/agents?s=abc', BASE).normalizedHref,
  '/agents?s=abc',
)
assert.equal(
  classifyLink('MAILTO:ops@example.com?subject=hi', BASE).normalizedHref,
  'mailto:ops@example.com?subject=hi',
)

// 8. Localhost port distinction (e.g. Corral on :8080 vs another local app on :3000).
assert.equal(isExternalLink('http://localhost:8080/agents', 'http://localhost:8080/'), false)
assert.equal(isExternalLink('http://localhost:3000/', 'http://localhost:8080/'), true)
assert.deepEqual(linkTargetProps('http://localhost:3000/', 'http://localhost:8080/'), {
  target: '_blank',
  rel: 'noopener noreferrer',
})

// 9. isAppRoutePath trailing slash and unknown path checks.
assert.equal(isAppRoutePath('/agents/'), true)
assert.equal(isAppRoutePath('/inbox/'), true)
assert.equal(isAppRoutePath('/subscriptions/'), true)
assert.equal(isAppRoutePath('/hosts/12/diagnostics/'), true)
assert.equal(isAppRoutePath('/admin/users/2/'), true)
assert.equal(isAppRoutePath('/invite/tok-123'), true)
assert.equal(isAppRoutePath('/api/me'), false)
assert.equal(isAppRoutePath('/THIRD-PARTY-NOTICES.txt'), false)
assert.equal(isAppRoutePath('/hosts/1/edit/extra'), false)
assert.equal(isAppRoutePath('/hosts/1/diagnostics/extra'), false)
assert.equal(isAppRoutePath('/admin/users/2/extra'), false)

// 9b. Source-level parity contract: EVERY SPA route declared in web/src/app.tsx
//     function route(...) MUST be recognized by isAppRoutePath() so <AppLink>
//     never degrades a client-side SPA route into a full-page reload / beforeunload.
{
  const appPath = fileURLToPath(new URL('../src/app.tsx', import.meta.url))
  const appSrc = readFileSync(appPath, 'utf8')
  const sf = ts.createSourceFile(appPath, appSrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
  let routeFn = null
  ts.forEachChild(sf, (node) => {
    if (ts.isFunctionDeclaration(node) && node.name?.text === 'route') {
      routeFn = node
    }
  })
  assert.ok(routeFn, 'expected function route(...) in web/src/app.tsx')

  const patterns = new Set()
  const visit = (node) => {
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.EqualsEqualsEqualsToken
    ) {
      if (ts.isIdentifier(node.left) && node.left.text === 'path' && ts.isStringLiteral(node.right)) {
        patterns.add(node.right.text)
      } else if (ts.isIdentifier(node.right) && node.right.text === 'path' && ts.isStringLiteral(node.left)) {
        patterns.add(node.left.text)
      }
    } else if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === 'match' &&
      node.arguments.length >= 2 &&
      ts.isStringLiteral(node.arguments[0]) &&
      ts.isIdentifier(node.arguments[1]) &&
      node.arguments[1].text === 'path'
    ) {
      patterns.add(node.arguments[0].text)
    }
    ts.forEachChild(node, visit)
  }
  visit(routeFn)

  const paramSamples = {
    ':id': '42',
    ':token': 'tok',
    ':cat': 'general',
    ':sub': 'profile',
  }
  const spaPatterns = [...patterns].filter((p) => !/^\/fwd(?:\/|$)/.test(p))
  assert.ok(
    spaPatterns.length >= 20,
    `expected at least 20 SPA routes in app.tsx route(), found ${spaPatterns.length}: ${spaPatterns.join(', ')}`,
  )
  for (const pat of spaPatterns) {
    const sample = pat.replace(/:[A-Za-z_]\w*/g, (param) => paramSamples[param] ?? 'sample')
    assert.equal(
      isAppRoutePath(sample),
      true,
      `app.tsx route ${JSON.stringify(pat)} (sample ${JSON.stringify(sample)}) is missing from linkPolicy.ts isAppRoutePath()`,
    )
    const info = classifyLink(sample, BASE)
    assert.equal(
      info.kind,
      'internal-app',
      `app.tsx route ${JSON.stringify(pat)} (sample ${JSON.stringify(sample)}) must classify as internal-app, got ${info.kind}`,
    )
    assert.equal(info.external, false)
    assert.equal(info.openInNewTab, false)
    assert.equal(info.spaPath, sample)
  }
}

// 10. isPlainPrimaryClick preserves Cmd/Ctrl/Shift/Alt+click and middle-click for native new-tab opening.
const click = (over = {}) => ({
  metaKey: false,
  ctrlKey: false,
  shiftKey: false,
  altKey: false,
  button: 0,
  defaultPrevented: false,
  ...over,
})
assert.equal(isPlainPrimaryClick(click()), true)
assert.equal(isPlainPrimaryClick(click({ metaKey: true })), false)
assert.equal(isPlainPrimaryClick(click({ ctrlKey: true })), false)
assert.equal(isPlainPrimaryClick(click({ shiftKey: true })), false)
assert.equal(isPlainPrimaryClick(click({ altKey: true })), false)
assert.equal(isPlainPrimaryClick(click({ button: 1 })), false) // middle click
assert.equal(isPlainPrimaryClick(click({ button: 2 })), false) // right click
assert.equal(isPlainPrimaryClick(click({ defaultPrevented: true })), false)

// 11. F5: AppLink renders plain text (never `<a href>`) when policy rejects a URL (including
//     control-character URLs), and writes normalizedHref when accepted.
{
  const React = (await import('react')).default
  const { renderToStaticMarkup } = await import('react-dom/server')
  globalThis.__TEST_LINK_REACT__ = React
  globalThis.window = { location: { href: BASE } }

  const linkPolicyUrl = `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
  const routerStubUrl = `data:text/javascript;base64,${Buffer.from('export function navigate() {}').toString('base64')}`
  const jsxRuntimeStubUrl = `data:text/javascript;base64,${Buffer.from(`
    const React = globalThis.__TEST_LINK_REACT__
    export function jsx(type, props, key) { return React.createElement(type, key !== undefined ? { ...props, key } : props) }
    export const jsxs = jsx
    export const Fragment = React.Fragment
  `).toString('base64')}`

  const appLinkSrc = readFileSync(fileURLToPath(new URL('../src/components/AppLink.tsx', import.meta.url)), 'utf8')
  let appLinkJs = ts.transpileModule(appLinkSrc, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.ReactJSX,
    },
  }).outputText
  appLinkJs = appLinkJs
    .replaceAll('"react/jsx-runtime"', `"${jsxRuntimeStubUrl}"`)
    .replaceAll("'react/jsx-runtime'", `'${jsxRuntimeStubUrl}'`)
    .replaceAll("'../linkPolicy'", `'${linkPolicyUrl}'`)
    .replaceAll('"../linkPolicy"', `"${linkPolicyUrl}"`)
    .replaceAll("'../router'", `'${routerStubUrl}'`)
    .replaceAll('"../router"', `"${routerStubUrl}"`)
  const { AppLink } = await import(`data:text/javascript;base64,${Buffer.from(appLinkJs).toString('base64')}`)

  // Rejected control-character link: must NOT emit <a or href=.
  const badHtml = renderToStaticMarkup(
    React.createElement(AppLink, { href: 'https://evil.example/\x07path' }, 'Click me'),
  )
  assert.ok(!badHtml.includes('<a'), `rejected link must not render <a>: ${badHtml}`)
  assert.ok(!badHtml.includes('href='), `rejected link must not emit href: ${badHtml}`)
  assert.ok(badHtml.includes('Click me'), `rejected link must preserve label text: ${badHtml}`)

  // Rejected javascript: link: must NOT emit <a or href=.
  const jsHtml = renderToStaticMarkup(
    React.createElement(AppLink, { href: 'javascript:alert(1)' }, 'Run'),
  )
  assert.ok(!jsHtml.includes('<a'), `javascript: link must not render <a>: ${jsHtml}`)
  assert.ok(jsHtml.includes('Run'))

  // Accepted link: emits normalized href (canonical scheme/host/port/path) + noopener noreferrer.
  const okHtml = renderToStaticMarkup(
    React.createElement(AppLink, { href: '  https://EXAMPLE.COM:443/a/../b  ' }, 'Docs'),
  )
  assert.ok(okHtml.includes('href="https://example.com/b"'), `expected normalized href, got: ${okHtml}`)
  assert.ok(okHtml.includes('rel="noopener noreferrer"'), `expected external rel, got: ${okHtml}`)
}

console.log('linkPolicy: all tests passed')
