import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}, jsx = false) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  const preamble = jsx ? `const React = globalThis.__TEST_REACT__\n` : ''
  return `data:text/javascript;base64,${Buffer.from(preamble + outputText).toString('base64')}`
}

globalThis.__TEST_REACT__ = React
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const providersUrl = loadTs('../src/lib/llmProviders.ts')
const providers = await import(providersUrl)

const iconStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export function LlmProviderIcon({ provider, size = 18 }) {
  return React.createElement('span', { className: 'llm-provider-icon', 'data-provider': provider, 'data-size': size })
}
`,
).toString('base64')}`

const compUrl = loadTs(
  '../src/components/ConnectionSummary.tsx',
  {
    '../i18n': i18nUrl,
    '../lib/llmProviders': providersUrl,
    './LlmProviderIcon': iconStubUrl,
  },
  true,
)
const { ConnectionSummary } = await import(compUrl)

// 1. describeLlmConnection accurately classifies default vs custom/modified URLs.
{
  const defaultDeepSeek = providers.describeLlmConnection({
    baseUrl: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    scope: 'user',
    lang: 'zh-CN',
    customLabel: '自定义',
  })
  assert.equal(defaultDeepSeek.configured, true)
  assert.equal(defaultDeepSeek.providerId, 'deepseek')
  assert.equal(defaultDeepSeek.host, 'api.deepseek.com')
  assert.equal(defaultDeepSeek.isDefaultUrl, true)

  const normalizedDefault = providers.describeLlmConnection({
    baseUrl: 'https://API.DEEPSEEK.COM:443/v1/chat/completions/',
    model: 'deepseek-flash',
    scope: 'user',
    lang: 'en',
    customLabel: 'Custom',
  })
  assert.equal(normalizedDefault.providerId, 'deepseek')
  assert.equal(normalizedDefault.isDefaultUrl, true)

  const speechDefault = providers.describeLlmConnection({
    baseUrl: 'https://api.openai.com/v1/audio/transcriptions',
    model: 'gpt-transcribe',
    scope: 'user',
    lang: 'zh-CN',
    customLabel: '自定义',
    presets: providers.SPEECH_PROVIDER_PRESETS,
  })
  assert.equal(speechDefault.providerId, 'openai')
  assert.equal(speechDefault.isDefaultUrl, true)

  const aliasBailian = providers.describeLlmConnection({
    baseUrl: 'https://dashscope-intl.aliyuncs.com/compatible-mode/v1',
    model: 'qwen3-asr-flash',
    scope: 'admin',
    lang: 'zh-CN',
    customLabel: '自定义',
    presets: providers.SPEECH_PROVIDER_PRESETS,
  })
  assert.equal(aliasBailian.providerId, 'bailian')
  assert.equal(aliasBailian.host, 'dashscope-intl.aliyuncs.com')
  assert.equal(aliasBailian.isDefaultUrl, false)

  const customConn = providers.describeLlmConnection({
    baseUrl: 'https://llm.example.org:8443/v1',
    model: 'my-model',
    scope: 'admin',
    lang: 'en',
    customLabel: 'Custom',
  })
  assert.equal(customConn.providerId, 'custom')
  assert.equal(customConn.host, 'llm.example.org:8443')
  assert.equal(customConn.isDefaultUrl, false)

  const unconfigured = providers.describeLlmConnection({
    baseUrl: '',
    model: '',
    scope: 'user',
    lang: 'zh-CN',
    customLabel: '自定义',
  })
  assert.equal(unconfigured.configured, false)
  assert.equal(unconfigured.isDefaultUrl, false)
}

// 2. Rendered ConnectionSummary hides host for default preset URL, shows host for custom/alias URL,
//    uses two structured lines without monospace or dangling middle-dot separators.
{
  i18n.setLang('en')
  const defaultSummary = providers.describeLlmConnection({
    baseUrl: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    scope: 'user',
    lang: 'en',
    customLabel: i18n.t('llm.conn.custom'),
  })
  const htmlEn = renderToStaticMarkup(
    React.createElement(ConnectionSummary, { summary: defaultSummary, hasKey: true }),
  )
  assert.ok(htmlEn.includes('class="conn-summary"'))
  assert.ok(htmlEn.includes('class="conn-summary-primary"'))
  assert.ok(htmlEn.includes('class="conn-summary-meta"'))
  assert.ok(htmlEn.includes('DeepSeek'))
  assert.ok(htmlEn.includes('deepseek-flash'))
  assert.ok(htmlEn.includes('API key set'))
  assert.ok(!htmlEn.includes('api.deepseek.com'), 'default preset URL must hide hostname')
  assert.ok(!htmlEn.includes('conn-summary-host'), 'default preset URL must not render host element')
  assert.ok(!htmlEn.includes('·'), 'summary must not use middle-dot separators')
  assert.ok(!htmlEn.includes('mono'), 'summary must not mix monospace styling')

  i18n.setLang('zh-CN')
  const customSummary = providers.describeLlmConnection({
    baseUrl: 'https://gateway.corp.example:8443/v1',
    model: 'qwen-flash',
    scope: 'admin',
    lang: 'zh-CN',
    customLabel: i18n.t('llm.conn.custom'),
  })
  const htmlCustom = renderToStaticMarkup(
    React.createElement(ConnectionSummary, {
      summary: customSummary,
      hasKey: true,
      keyHint: '4821',
    }),
  )
  assert.ok(htmlCustom.includes('自定义'))
  assert.ok(htmlCustom.includes('qwen-flash'))
  assert.ok(htmlCustom.includes('class="conn-summary-host">gateway.corp.example:8443</span>'))
  assert.ok(htmlCustom.includes('class="conn-summary-key">密钥末四位 4821</span>'))
  assert.ok(!htmlCustom.includes('·'), 'custom summary must not use middle-dot separators')
  assert.ok(!htmlCustom.includes('mono'), 'custom summary must not mix monospace styling')

  // Built-in provider on alternate/alias URL also displays hostname.
  const aliasSummary = providers.describeLlmConnection({
    baseUrl: 'https://dashscope-intl.aliyuncs.com/compatible-mode/v1',
    model: 'qwen3-asr-flash',
    scope: 'admin',
    lang: 'zh-CN',
    customLabel: i18n.t('llm.conn.custom'),
    presets: providers.SPEECH_PROVIDER_PRESETS,
  })
  const htmlAlias = renderToStaticMarkup(
    React.createElement(ConnectionSummary, { summary: aliasSummary, hasKey: false }),
  )
  assert.ok(htmlAlias.includes('阿里云百炼'))
  assert.ok(htmlAlias.includes('class="conn-summary-host">dashscope-intl.aliyuncs.com</span>'))
  assert.ok(htmlAlias.includes('class="conn-summary-key">未设置密钥</span>'))
  assert.ok(!htmlAlias.includes('·'))
}

// 3. All 4 summary call sites use ConnectionSummary and old duplicate markup/styles are gone.
{
  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  const adminSrc = readFileSync(fileURLToPath(new URL('../src/pages/AdminSystemSettings.tsx', import.meta.url)), 'utf8')
  const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')

  const settingsMatches = settingsSrc.match(/<ConnectionSummary\b/g) ?? []
  const adminMatches = adminSrc.match(/<ConnectionSummary\b/g) ?? []
  assert.equal(settingsMatches.length, 2, 'Settings.tsx must render ConnectionSummary in 2 places')
  assert.equal(adminMatches.length, 2, 'AdminSystemSettings.tsx must render ConnectionSummary in 2 places')

  assert.ok(!settingsSrc.includes('user-aux-summary'))
  assert.ok(!settingsSrc.includes('user-aux-provider'))
  assert.ok(!adminSrc.includes('admin-sys-aux-detail'))
  assert.ok(!adminSrc.includes('admin-sys-aux-sep'))

  assert.ok(cssSrc.includes('.conn-summary {'))
  assert.ok(!cssSrc.includes('.user-aux-summary'))
  assert.ok(!cssSrc.includes('.admin-sys-aux-detail'))
}

console.log('connection summary: all tests passed')
