import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/lib/llmProviders.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { inferModelProvider, resolveModelProvider } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

const cases = [
  // Anthropic
  ['opus', 'Opus', 'anthropic'],
  ['opus[1m]', 'Opus (1M)', 'anthropic'],
  ['sonnet', 'Sonnet', 'anthropic'],
  ['haiku', 'Haiku', 'anthropic'],
  ['opusplan', 'OpusPlan', 'anthropic'],
  ['claude-opus-5-5', 'Claude Opus 5.5', 'anthropic'],
  ['us.anthropic.claude-sonnet-5-5-v1:0', '', 'anthropic'],
  ['openrouter/anthropic/claude-sonnet-4', '', 'anthropic'],
  // OpenAI
  ['gpt-5.3-codex', 'GPT-5.3 Codex', 'openai'],
  ['gpt-4.1', 'GPT-4.1', 'openai'],
  ['o1', 'o1', 'openai'],
  ['o3-mini', 'o3-mini', 'openai'],
  ['o4-mini', 'o4-mini', 'openai'],
  ['codex', 'Codex', 'openai'],
  ['openrouter/openai/gpt-5', '', 'openai'],
  // Google Gemini
  ['gemini-4-neon-high', 'Gemini 4 Neon (High)', 'gemini'],
  ['gemini-2.5-pro', 'Gemini 2.5 Pro', 'gemini'],
  ['gemma-3-27b', 'Gemma 3', 'gemini'],
  ['openrouter/google/gemini-2.5-pro', '', 'gemini'],
  // DeepSeek
  ['deepseek-v4-pro', 'DeepSeek V4 Pro', 'deepseek'],
  ['opencode-go/deepseek-v4-pro', 'DeepSeek V4 Pro', 'deepseek'],
  ['deepseek/deepseek-reasoner', '', 'deepseek'],
  // Moonshot Kimi
  ['kimi-k2', 'Kimi K2', 'moonshot'],
  ['moonshot-v1-8k', '', 'moonshot'],
  ['openrouter/moonshotai/kimi-k2', '', 'moonshot'],
  // Zhipu GLM
  ['glm-4.7-flash', 'GLM-4.7 Flash', 'zhipu'],
  ['z-ai/glm-5', '', 'zhipu'],
  ['zhipuai/chatglm-4', '', 'zhipu'],
  // Alibaba Qwen / Bailian
  ['qwen3-coder', 'Qwen3 Coder', 'bailian'],
  ['qwq-32b', '', 'bailian'],
  // OpenCode provider/model prefixes
  ['anthropic/custom-alias', '', 'anthropic'],
  ['google-vertex-anthropic/custom-alias', '', 'anthropic'],
  ['azure-openai/custom-alias', '', 'openai'],
  ['google-vertex/custom-alias', '', 'gemini'],
  ['google-generative-ai/custom-alias', '', 'gemini'],
  ['moonshotai-cn/custom-alias', '', 'moonshot'],
  ['kimi-for-coding/custom-alias', '', 'moonshot'],
  ['zai-coding-plan/custom-alias', '', 'zhipu'],
  ['zhipuai-coding-plan/custom-alias', '', 'zhipu'],
  ['alibaba-cn/custom-alias', '', 'bailian'],
  ['alibaba-coding-plan-cn/custom-alias', '', 'bailian'],
  ['groq/llama-3.3-70b-versatile', '', 'groq'],
  ['groq/deepseek-r1-distill-llama-70b', '', 'deepseek'],
  ['siliconflow/meta-llama/Llama-3.3-70B', '', 'siliconflow'],
  ['siliconflow/Qwen/Qwen3-Coder', '', 'bailian'],
  ['ollama/llama3.3', '', 'ollama'],
  ['ollama/qwen3:8b', '', 'bailian'],
  ['openrouter/meta-llama/llama-3.3-70b', '', 'openrouter'],
  ['openrouter/google/custom-alias', '', 'gemini'],
  ['opencode/big-pickle', 'Big Pickle', null],
  // Unrecognized -> null (no icon shown, no false positives)
  ['swe-2-high', 'SWE-2 · high', null],
  ['fusion', 'Fusion', null],
  ['adaptive', 'Adaptive', null],
  ['llama-3.3-70b', 'Llama 3.3 70B', null],
  ['foo3', '', null],
  ['go1', '', null],
  ['custom-model', 'My Model', null],
  ['', '', null],
]

for (const [value, label, want] of cases) {
  assert.equal(
    inferModelProvider(value, label),
    want,
    `inferModelProvider(${JSON.stringify(value)}, ${JSON.stringify(label)})`,
  )
}

// resolveModelProvider respects explicit valid backend provider and falls back to inference.
assert.equal(resolveModelProvider({ value: 'my-alias', provider: 'anthropic' }), 'anthropic')
assert.equal(resolveModelProvider({ value: 'my-alias', provider: 'unknown-vendor' }), null)
assert.equal(resolveModelProvider({ value: 'gpt-5.4' }), 'openai')
assert.equal(resolveModelProvider({ value: 'swe-2-high' }), null)

console.log('model provider inference tests: ok')
