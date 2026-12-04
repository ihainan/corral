// Shared LLM provider presets, URL normalization/inference, and connection summary helpers.
// Kept pure (React-free, no Vite-only asset imports) so Node unit tests can import it directly
// and future features (e.g. speech recognition providers) can extend the same data-driven pattern.

export type LlmProviderScope = 'admin' | 'user'

export type LlmPresetId =
  | 'openai'
  | 'openrouter'
  | 'gemini'
  | 'anthropic'
  | 'deepseek'
  | 'bailian'
  | 'siliconflow'
  | 'groq'
  | 'moonshot'
  | 'zhipu'
  | 'ollama'

export type LlmProviderId = LlmPresetId | 'custom'

export interface LlmProviderPreset {
  id: LlmPresetId
  nameZh: string
  nameEn: string
  baseUrl: string
  aliases?: readonly string[]
  defaultModel: string
  adminOnly?: boolean
  keyOptional?: boolean
}

// Verified OpenAI-compatible provider presets.
export const LLM_PROVIDER_PRESETS: readonly LlmProviderPreset[] = [
  {
    id: 'openai',
    nameZh: 'OpenAI',
    nameEn: 'OpenAI',
    baseUrl: 'https://api.openai.com/v1',
    defaultModel: 'gpt-4.1-nano',
  },
  {
    id: 'openrouter',
    nameZh: 'OpenRouter',
    nameEn: 'OpenRouter',
    baseUrl: 'https://openrouter.ai/api/v1',
    defaultModel: 'google/gemini-2.5-flash-lite',
  },
  {
    id: 'gemini',
    nameZh: 'Google Gemini',
    nameEn: 'Google Gemini',
    baseUrl: 'https://generativelanguage.googleapis.com/v1beta/openai',
    defaultModel: 'gemini-2.5-flash-lite',
  },
  {
    id: 'anthropic',
    nameZh: 'Anthropic',
    nameEn: 'Anthropic',
    baseUrl: 'https://api.anthropic.com/v1',
    defaultModel: 'claude-haiku-5-5',
  },
  {
    id: 'deepseek',
    nameZh: 'DeepSeek',
    nameEn: 'DeepSeek',
    baseUrl: 'https://api.deepseek.com/v1',
    aliases: ['https://api.deepseek.com'],
    defaultModel: 'deepseek-flash',
  },
  {
    id: 'bailian',
    nameZh: '阿里云百炼',
    nameEn: 'Alibaba Bailian',
    baseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
    aliases: ['https://dashscope-intl.aliyuncs.com/compatible-mode/v1'],
    defaultModel: 'qwen-flash',
  },
  {
    id: 'siliconflow',
    nameZh: '硅基流动',
    nameEn: 'SiliconFlow',
    baseUrl: 'https://api.siliconflow.cn/v1',
    aliases: ['https://api.siliconflow.com/v1'],
    defaultModel: 'Qwen/Qwen2.5-7B-Instruct',
  },
  {
    id: 'groq',
    nameZh: 'Groq',
    nameEn: 'Groq',
    baseUrl: 'https://api.groq.com/openai/v1',
    defaultModel: 'llama-3.1-8b-instant',
  },
  {
    id: 'moonshot',
    nameZh: '月之暗面 Kimi',
    nameEn: 'Moonshot Kimi',
    baseUrl: 'https://api.moonshot.cn/v1',
    aliases: ['https://api.moonshot.ai/v1'],
    defaultModel: 'kimi-k3',
  },
  {
    id: 'zhipu',
    nameZh: '智谱',
    nameEn: 'Zhipu',
    baseUrl: 'https://open.bigmodel.cn/api/paas/v4',
    aliases: ['https://api.z.ai/api/paas/v4'],
    defaultModel: 'glm-4.7-flash',
  },
  {
    id: 'ollama',
    nameZh: 'Ollama（本机）',
    nameEn: 'Ollama (Local)',
    baseUrl: 'http://localhost:11434/v1',
    aliases: ['http://127.0.0.1:11434/v1'],
    defaultModel: 'qwen3:8b',
    adminOnly: true,
    keyOptional: true,
  },
]

// Verified speech-to-text provider presets (Alibaba Bailian qwen3-asr-flash is default).
export const SPEECH_PROVIDER_PRESETS: readonly LlmProviderPreset[] = [
  {
    id: 'bailian',
    nameZh: '阿里云百炼',
    nameEn: 'Alibaba Bailian',
    baseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
    aliases: ['https://dashscope-intl.aliyuncs.com/compatible-mode/v1'],
    defaultModel: 'qwen3-asr-flash',
  },
  {
    id: 'openai',
    nameZh: 'OpenAI',
    nameEn: 'OpenAI',
    baseUrl: 'https://api.openai.com/v1',
    defaultModel: 'gpt-transcribe',
  },
  {
    id: 'openrouter',
    nameZh: 'OpenRouter',
    nameEn: 'OpenRouter',
    baseUrl: 'https://openrouter.ai/api/v1',
    defaultModel: 'qwen/qwen3-asr-1.7b',
  },
  {
    id: 'groq',
    nameZh: 'Groq',
    nameEn: 'Groq',
    baseUrl: 'https://api.groq.com/openai/v1',
    defaultModel: 'whisper-large-v3-turbo',
  },
  {
    id: 'siliconflow',
    nameZh: '硅基流动',
    nameEn: 'SiliconFlow',
    baseUrl: 'https://api.siliconflow.cn/v1',
    aliases: ['https://api.siliconflow.com/v1'],
    defaultModel: 'FunAudioLLM/SenseVoiceSmall',
  },
]

export function llmProvidersForScope(
  scope: LlmProviderScope,
  presets: readonly LlmProviderPreset[] = LLM_PROVIDER_PRESETS,
): LlmProviderPreset[] {
  return presets.filter((p) => scope === 'admin' || !p.adminOnly)
}

export function getLlmProviderPreset(
  id: LlmProviderId,
  presets: readonly LlmProviderPreset[] = LLM_PROVIDER_PRESETS,
): LlmProviderPreset | undefined {
  if (id === 'custom') return undefined
  return presets.find((p) => p.id === id)
}

export function llmProviderName(preset: LlmProviderPreset, lang: string): string {
  return lang.startsWith('zh') ? preset.nameZh : preset.nameEn
}

// Normalize a base URL for preset matching: lowercase scheme & host, drop default port,
// strip trailing /chat/completions and trailing slashes.
export function normalizeLlmBaseUrl(raw: string): string {
  const s = raw.trim()
  if (!s) return ''
  try {
    const u = new URL(s)
    const scheme = u.protocol.toLowerCase()
    if (scheme !== 'http:' && scheme !== 'https:') return ''
    if (!u.hostname || u.username || u.password || u.search || u.hash) return ''
    let port = u.port
    if ((scheme === 'http:' && port === '80') || (scheme === 'https:' && port === '443')) {
      port = ''
    }
    const host = port ? `${u.hostname.toLowerCase()}:${port}` : u.hostname.toLowerCase()
    let path = u.pathname.replace(/\/+$/, '')
    if (path.endsWith('/chat/completions')) {
      path = path.slice(0, -'/chat/completions'.length).replace(/\/+$/, '')
    } else if (path.endsWith('/audio/transcriptions')) {
      path = path.slice(0, -'/audio/transcriptions'.length).replace(/\/+$/, '')
    }
    return `${scheme}//${host}${path}`
  } catch {
    return ''
  }
}

export function inferLlmProviderFromUrl(
  rawUrl: string | null | undefined,
  scope: LlmProviderScope = 'admin',
  presets: readonly LlmProviderPreset[] = LLM_PROVIDER_PRESETS,
): LlmProviderPreset | null {
  const norm = normalizeLlmBaseUrl(rawUrl ?? '')
  if (!norm) return null
  const candidates = llmProvidersForScope(scope, presets)
  for (const preset of candidates) {
    if (normalizeLlmBaseUrl(preset.baseUrl) === norm) return preset
    if (preset.aliases) {
      for (const alias of preset.aliases) {
        if (normalizeLlmBaseUrl(alias) === norm) return preset
      }
    }
  }
  return null
}

export function hostnameOfLlmUrl(rawUrl: string | null | undefined): string {
  const s = (rawUrl ?? '').trim()
  if (!s) return ''
  try {
    const u = new URL(s)
    const scheme = u.protocol.toLowerCase()
    const port = u.port
    if (port && !((scheme === 'http:' && port === '80') || (scheme === 'https:' && port === '443'))) {
      return `${u.hostname.toLowerCase()}:${port}`
    }
    return u.hostname.toLowerCase()
  } catch {
    return ''
  }
}

export function isPresetDefaultModel(
  model: string,
  presets: readonly LlmProviderPreset[] = LLM_PROVIDER_PRESETS,
): boolean {
  const m = model.trim()
  if (!m) return true
  return presets.some((p) => p.defaultModel === m)
}

export interface LlmConnectionSummary {
  configured: boolean
  providerId: LlmProviderId
  providerName: string
  model: string
  host: string
  isDefaultUrl: boolean
}

export function describeLlmConnection(opts: {
  baseUrl?: string | null
  model?: string | null
  scope: LlmProviderScope
  lang: string
  customLabel: string
  presets?: readonly LlmProviderPreset[]
}): LlmConnectionSummary {
  const baseUrl = (opts.baseUrl ?? '').trim()
  const model = (opts.model ?? '').trim()
  const host = hostnameOfLlmUrl(baseUrl)
  const configured = Boolean(baseUrl && model)
  if (!configured) {
    return {
      configured: false,
      providerId: 'custom',
      providerName: '',
      model,
      host,
      isDefaultUrl: false,
    }
  }
  const preset = inferLlmProviderFromUrl(baseUrl, opts.scope, opts.presets)
  if (preset) {
    const isDefaultUrl = normalizeLlmBaseUrl(baseUrl) === normalizeLlmBaseUrl(preset.baseUrl)
    return {
      configured: true,
      providerId: preset.id,
      providerName: llmProviderName(preset, opts.lang),
      model,
      host,
      isDefaultUrl,
    }
  }
  return {
    configured: true,
    providerId: 'custom',
    providerName: opts.customLabel,
    model,
    host,
    isDefaultUrl: false,
  }
}

export function validateLlmBaseUrlInput(
  raw: string,
  allowEmpty = false,
): { ok: true; value: string } | { ok: false; code: 'required' | 'tooLong' | 'invalidUrl' } {
  const s = raw.trim()
  if (!s) {
    return allowEmpty ? { ok: true, value: '' } : { ok: false, code: 'required' }
  }
  if (s.length > 512) return { ok: false, code: 'tooLong' }
  if (s.includes('?') || s.includes('#')) return { ok: false, code: 'invalidUrl' }
  try {
    const u = new URL(s)
    if (
      (u.protocol !== 'http:' && u.protocol !== 'https:') ||
      !u.hostname ||
      u.hostname.includes('%') ||
      u.username ||
      u.password ||
      u.search !== '' ||
      u.hash !== ''
    ) {
      return { ok: false, code: 'invalidUrl' }
    }
  } catch {
    return { ok: false, code: 'invalidUrl' }
  }
  return { ok: true, value: s.replace(/\/+$/, '') }
}

// Live reverse-inference for URL input edits (e.g. inside the "Advanced" URL field):
// selects the matching preset when the edited URL matches one in scope, else "custom".
export function resolveProviderForUrlInput(
  rawUrl: string,
  scope: LlmProviderScope,
  presets: readonly LlmProviderPreset[] = LLM_PROVIDER_PRESETS,
): LlmProviderId {
  const matched = inferLlmProviderFromUrl(rawUrl, scope, presets)
  return matched ? matched.id : 'custom'
}

// Guard against stale async /models responses arriving after the user switched
// provider, edited the URL, or changed the API key.
export function isModelsFetchResponseCurrent(opts: {
  reqSeq: number
  latestSeq: number
  reqUrl: string
  currentUrl: string
  aborted?: boolean
}): boolean {
  if (opts.aborted || opts.reqSeq !== opts.latestSeq) return false
  const reqNorm = normalizeLlmBaseUrl(opts.reqUrl)
  const curNorm = normalizeLlmBaseUrl(opts.currentUrl)
  return Boolean(reqNorm && reqNorm === curNorm)
}
