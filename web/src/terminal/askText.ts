import { getLang, t } from '../i18n'
import askTextData from './askTextData.json'

// The words of an agent's permission prompt and wait-kind copy as the person
// reads them. The translation and wait-kind tables live in askTextData.json
// and are shared with the gateway notifier (internal/web) so browser dialogs,
// in-page sub-agent banners, and push alerts agree.

export type WaitKind = keyof typeof askTextData.waitKinds
type AskLang = ReturnType<typeof getLang>

const WAIT_KINDS = new Set<string>(Object.keys(askTextData.waitKinds))

export function normalizeWaitKind(kind?: string): WaitKind {
  if (kind && WAIT_KINDS.has(kind)) return kind as WaitKind
  return 'waiting'
}

export function waitKindLabel(kind?: string, lang: AskLang = getLang()): string {
  const entry = askTextData.waitKinds[normalizeWaitKind(kind)]
  return lang === 'zh-CN' ? entry.zh : entry.en
}

export function subagentWaitingBannerText(name: string, kind?: string, lang: AskLang = getLang()): string {
  const entry = askTextData.waitKinds[normalizeWaitKind(kind)]
  const tpl = lang === 'zh-CN' ? entry.bannerZh : entry.bannerEn
  return tpl.replace('{name}', name)
}

export function subagentWaitingSummaryText(names: string[], lang: AskLang = getLang()): string {
  const multi = askTextData.waitMulti
  const sep = lang === 'zh-CN' ? multi.sepZh : multi.sepEn
  const tpl = lang === 'zh-CN' ? multi.zh : multi.en
  return tpl.replace('{n}', String(names.length)).replace('{names}', names.join(sep))
}

interface Rule {
  re: RegExp
  zh: string
}

function compile(list: { pattern: string; zh: string }[]): Rule[] {
  return list.map((r) => ({ re: new RegExp(r.pattern, 'i'), zh: r.zh }))
}

function applyTemplate(tpl: string, m: RegExpExecArray): string {
  return tpl.replace(/\$(\d+)/g, (_, idx) => m[Number(idx)] ?? '')
}

const zhChoices: Rule[] = compile(askTextData.choices)
const zhQuestions: Rule[] = compile(askTextData.questions)

// What a choice does beyond this once, by Claude Code's, Codex's, or Devin's
// words (whatever the language shown): a rule kept (not asked again), the
// session's permission mode changed, a local CLI installation update, or a
// high-risk bypass mode.
export function lasting(label: string): 'rule' | 'mode' | 'danger' | 'install' | undefined {
  const l = label.trim()
  if (/^Bypass mode$/i.test(l)) return 'danger'
  if (/^Accept edits mode$/i.test(l)) return 'mode'
  if (/^Update now\b/i.test(l)) return 'install'
  if (/^Allow \((?!Once\b).+\)$/i.test(l)) return 'rule'
  if (/^Yes,? and (?:switch to|use) (?:accept edits|auto mode)\b|^Yes,? allow all edits (?:during|in) this session\b/i.test(l)) return 'mode'
  if (/^Yes,? and (?:don['’]t ask again|always allow)\b/i.test(l)) return 'rule'
  return undefined
}

const TOUCH_KEY_HINT_RE = /\s*\((?:esc|y|p|a)\)\s*$/i

function isTouchDevice(): boolean {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(pointer: coarse)').matches
}

export function choiceText(label: string, opts?: { touch?: boolean }): { text: string; original?: string } {
  if (getLang() !== 'zh-CN') {
    const touch = opts?.touch ?? isTouchDevice()
    if (touch && TOUCH_KEY_HINT_RE.test(label)) {
      return { text: label.replace(TOUCH_KEY_HINT_RE, '').trim(), original: label }
    }
    return { text: label }
  }
  const trimmed = label.trim()
  for (const r of zhChoices) {
    const m = r.re.exec(trimmed)
    if (m) return { text: applyTemplate(r.zh, m), original: label }
  }
  return { text: label }
}

export function questionText(q: string): string {
  if (getLang() !== 'zh-CN') return q
  const trimmed = q.trim()
  for (const r of zhQuestions) {
    const m = r.re.exec(trimmed)
    if (m) return applyTemplate(r.zh, m)
  }
  return q
}

// An agent's name as the person reads it (claude, codex…: its process's).
export function agentName(agent?: string): string {
  switch (agent) {
    case 'claude':
      return 'Claude'
    case 'codex':
      return 'Codex'
    case 'opencode':
      return 'OpenCode'
    case 'gemini':
      return 'Gemini'
    case 'agy':
    case 'antigravity':
      return 'Antigravity'
    case 'devin':
      return 'Devin'
    case 'pi':
      return 'pi'
  }
  return t('convo.agentAny')
}
