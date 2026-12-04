// Official provider icons bundled locally from @lobehub/icons-static-svg (MIT License).
// Rendered inline so monochrome SVGs inherit currentColor in both light and dark themes
// and multi-color SVGs never collide on <defs> IDs across multiple instances.
import { useId, useMemo } from 'react'
import { Globe } from 'lucide-react'
import type { LlmPresetId, LlmProviderId } from '../lib/llmProviders'
import anthropicSvg from '../assets/llm-providers/anthropic.svg?raw'
import bailianSvg from '../assets/llm-providers/bailian-color.svg?raw'
import deepseekSvg from '../assets/llm-providers/deepseek-color.svg?raw'
import geminiSvg from '../assets/llm-providers/gemini-color.svg?raw'
import groqSvg from '../assets/llm-providers/groq.svg?raw'
import kimiSvg from '../assets/llm-providers/kimi-color.svg?raw'
import ollamaSvg from '../assets/llm-providers/ollama.svg?raw'
import openaiSvg from '../assets/llm-providers/openai.svg?raw'
import openrouterSvg from '../assets/llm-providers/openrouter.svg?raw'
import siliconflowSvg from '../assets/llm-providers/siliconcloud-color.svg?raw'
import zhipuSvg from '../assets/llm-providers/zhipu-color.svg?raw'

const RAW_SVG: Record<LlmPresetId, string> = {
  openai: openaiSvg,
  openrouter: openrouterSvg,
  gemini: geminiSvg,
  anthropic: anthropicSvg,
  deepseek: deepseekSvg,
  bailian: bailianSvg,
  siliconflow: siliconflowSvg,
  groq: groqSvg,
  moonshot: kimiSvg,
  zhipu: zhipuSvg,
  ollama: ollamaSvg,
}

function scopeSvgIds(raw: string, prefix: string): string {
  const clean = raw.replace(/<title>[\s\S]*?<\/title>/g, '')
  const ids = new Set<string>()
  for (const m of clean.matchAll(/\bid="([^"]+)"/g)) {
    ids.add(m[1])
  }
  if (ids.size === 0) return clean
  let out = clean
  for (const id of ids) {
    const scoped = `${prefix}-${id}`
    out = out.replaceAll(`id="${id}"`, `id="${scoped}"`).replaceAll(`url(#${id})`, `url(#${scoped})`)
  }
  return out
}

export function LlmProviderIcon({
  provider,
  size = 18,
  className,
}: {
  provider: LlmProviderId
  size?: number
  className?: string
}) {
  const uid = useId().replace(/[^a-zA-Z0-9_-]/g, '')
  const markup = useMemo(() => {
    if (provider === 'custom') return ''
    return scopeSvgIds(RAW_SVG[provider], `lp-${uid}`)
  }, [provider, uid])

  if (provider === 'custom') {
    return (
      <span
        className={'llm-provider-icon is-custom' + (className ? ' ' + className : '')}
        style={{ width: size, height: size }}
        aria-hidden="true"
      >
        <Globe size={Math.round(size * 0.9)} strokeWidth={1.75} />
      </span>
    )
  }

  return (
    <span
      className={'llm-provider-icon' + (className ? ' ' + className : '')}
      style={{ width: size, height: size }}
      aria-hidden="true"
      dangerouslySetInnerHTML={{ __html: markup }}
    />
  )
}
